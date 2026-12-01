package provider

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// DefaultK3sVersion is the pinned k3s release the bootstrap installs.
// UNVERIFIED on a real host: E00 (Phase 0 measurements) confirms the pin and
// the flag set. Change it here only together with the golden file.
const DefaultK3sVersion = "v1.33.5+k3s1"

// MinK3sVersion is the oldest accepted k3s_version: the first release whose bundled Traefik chart
// (34) reads `certificatesResolvers` from deploy/base/traefik-config.yaml. Older charts (27) ignore
// it without a word and no certificate is ever issued.
const MinK3sVersion = "v1.32.2+k3s1"

func k3sOlderThan(v, min string) bool {
	parse := func(s string) (n [3]int) {
		_, _ = fmt.Sscanf(s, "v%d.%d.%d", &n[0], &n[1], &n[2])
		return n
	}
	a, b := parse(v), parse(min)
	return slices.Compare(a[:], b[:]) < 0
}

// Default k3s network CIDRs (SPEC.md section 3.1).
const (
	DefaultPodCIDR     = "10.42.0.0/16"
	DefaultServiceCIDR = "10.43.0.0/16"
)

// ImageTarball is a container image archive pre-seeded into k3s's
// agent/images directory so containerd imports it at start.
type ImageTarball struct {
	Name   string // file name, e.g. can-core.tar.zst
	URL    string // https URL
	SHA256 string // 64 hex chars; verified before use
}

// BootstrapOptions parameterise the generated host bootstrap script.
type BootstrapOptions struct {
	K3sVersion    string
	NodeName      string
	SSHPort       int
	OperatorCIDR  string // optional: restrict SSH to this IP or CIDR
	PodCIDR       string
	ServiceCIDR   string
	SwapMB        int // 0 = 1024
	ImageTarballs []ImageTarball
}

var (
	reVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+\+k3s[0-9]+$`)
	reNode    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	reTarName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,80}\.(tar|tar\.gz|tar\.zst)$`)
	reURL     = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~%/+-]*)?$`)
	reSHA     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (o *BootstrapOptions) normalise() error {
	if o.K3sVersion == "" {
		o.K3sVersion = DefaultK3sVersion
	}
	if o.PodCIDR == "" {
		o.PodCIDR = DefaultPodCIDR
	}
	if o.ServiceCIDR == "" {
		o.ServiceCIDR = DefaultServiceCIDR
	}
	if o.SSHPort == 0 {
		o.SSHPort = 22
	}
	if o.SwapMB == 0 {
		o.SwapMB = 1024
	}
	if o.NodeName == "" {
		o.NodeName = "can"
	}
	// Every value below is interpolated into a shell script: allow-list only.
	switch {
	case !reVersion.MatchString(o.K3sVersion):
		return fmt.Errorf("k3s version %q: want a pinned release like v1.33.5+k3s1", o.K3sVersion)
	case k3sOlderThan(o.K3sVersion, MinK3sVersion):
		return fmt.Errorf("k3s version %q is too old: %s or later is needed, or Traefik gets no certificate resolver", o.K3sVersion, MinK3sVersion)
	case !reNode.MatchString(o.NodeName):
		return fmt.Errorf("node name %q is not a valid hostname label", o.NodeName)
	case o.SSHPort < 1 || o.SSHPort > 65535:
		return fmt.Errorf("ssh port %d out of range", o.SSHPort)
	case o.SwapMB < 128 || o.SwapMB > 16384:
		return fmt.Errorf("swap size %d MB out of range 128..16384", o.SwapMB)
	}
	for _, c := range []struct{ name, v string }{{"pod CIDR", o.PodCIDR}, {"service CIDR", o.ServiceCIDR}} {
		if _, err := netip.ParsePrefix(c.v); err != nil {
			return fmt.Errorf("%s %q: %w", c.name, c.v, err)
		}
	}
	if o.OperatorCIDR != "" {
		if _, err := netip.ParsePrefix(o.OperatorCIDR); err != nil {
			a, aerr := netip.ParseAddr(o.OperatorCIDR)
			if aerr != nil {
				return fmt.Errorf("operator address %q is not an IP or CIDR", o.OperatorCIDR)
			}
			o.OperatorCIDR = netip.PrefixFrom(a, a.BitLen()).String()
		}
	}
	seen := map[string]bool{}
	for _, t := range o.ImageTarballs {
		switch {
		case !reTarName.MatchString(t.Name):
			return fmt.Errorf("image tarball name %q is not allowed", t.Name)
		case !reURL.MatchString(t.URL):
			return fmt.Errorf("image tarball URL %q must be a plain https URL", t.URL)
		case !reSHA.MatchString(t.SHA256):
			return fmt.Errorf("image tarball %s: sha256 must be 64 lowercase hex characters", t.Name)
		case seen[t.Name]:
			return fmt.Errorf("duplicate image tarball %q", t.Name)
		}
		seen[t.Name] = true
	}
	return nil
}

// Bootstrap generates the idempotent host bootstrap script as text.
func Bootstrap(o BootstrapOptions) (string, error) {
	if err := o.normalise(); err != nil {
		return "", err
	}
	var b bytes.Buffer
	data := struct {
		BootstrapOptions
		FirewallScript string
	}{o, FirewallScript()}
	if err := bootstrapTmpl.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// MaxCloudInitBytes is the user-data size limit of the supported clouds
// (Hetzner: 32 KiB).
const MaxCloudInitBytes = 32 * 1024

// CloudInit wraps the bootstrap script as #cloud-config user-data. The script
// is gzipped (the size limit) and base64-encoded so no quoting issue can reach
// YAML; cloud-init's write_files decodes "gz+b64" itself.
func CloudInit(o BootstrapOptions) (string, error) {
	script, err := Bootstrap(o)
	if err != nil {
		return "", err
	}
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write([]byte(script)); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	ci := "#cloud-config\n" +
		"write_files:\n" +
		"  - path: /usr/local/sbin/can-bootstrap.sh\n" +
		"    permissions: '0700'\n" +
		"    owner: root:root\n" +
		"    encoding: gz+b64\n" +
		"    content: " + base64.StdEncoding.EncodeToString(packed.Bytes()) + "\n" +
		"runcmd:\n" +
		"  - [bash, -c, \"/usr/local/sbin/can-bootstrap.sh >>/var/log/can-bootstrap.log 2>&1\"]\n"
	if len(ci) > MaxCloudInitBytes {
		return "", fmt.Errorf("cloud-init user-data is %d bytes, limit %d (use fewer image tarballs)", len(ci), MaxCloudInitBytes)
	}
	return ci, nil
}

// BootstrapDoneMarker is written last by the bootstrap script. Its presence
// is how `can up` (and status) knows a cloud-init run finished.
const BootstrapDoneMarker = "/var/lib/can/bootstrap.done"

// UninstallScript removes k3s, can-core state and the node isolation rules but
// leaves the box (and its ufw firewall and swap) alone, as `make down` promises for the ssh provider.
func UninstallScript() string {
	return `#!/usr/bin/env bash
set -euo pipefail
echo "CAN_STEP: remove-node-firewall"
if [ -x /usr/local/sbin/can-firewall ]; then
  /usr/local/sbin/can-firewall uninstall
fi
echo "CAN_STEP: uninstall-k3s"
if [ -x /usr/local/bin/k3s-uninstall.sh ]; then
  /usr/local/bin/k3s-uninstall.sh
else
  echo "k3s is not installed; nothing to uninstall"
fi
echo "CAN_STEP: remove-can-state"
rm -rf /var/lib/can /etc/can
echo "CAN_UNINSTALL_DONE"
`
}

var bootstrapTmpl = template.Must(template.New("bootstrap").Parse(`#!/usr/bin/env bash
# Generated by can (epic E06). Idempotent: running it again converges.
# Hand edits are lost; change the generator in core/provider/bootstrap.go.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive

K3S_VERSION='{{.K3sVersion}}'
SSH_PORT='{{.SSHPort}}'
POD_CIDR='{{.PodCIDR}}'
SERVICE_CIDR='{{.ServiceCIDR}}'
SWAP_MB='{{.SwapMB}}'

config_new=''
installer=''
installer_log=''
trap 'rm -f "$config_new" "$installer" "$installer_log"' EXIT

step() { echo "CAN_STEP: $1"; }
warn() { echo "CAN_WARN: $1"; }

# Release downloads fail now and then, also with statuses (618 for one) that "curl --retry" does
# not treat as transient, so each download gets a few attempts, with growing pauses. A client
# error (4xx) will not change by asking again, except a request timeout (408) or a rate limit (429).
DOWNLOAD_ATTEMPTS=5
backoff() { # backoff ATTEMPT WHAT
  local pause=$(($1 * $1 * 5))
  warn "download of $2 failed (attempt $1 of ${DOWNLOAD_ATTEMPTS}), retrying in ${pause}s"
  sleep "$pause"
}
download() { # download DEST URL WHAT
  local n=1 status
  until status=$(curl -fsSL -o "$1" -w '%{http_code}' "$2"); do
    case "$status" in
      408 | 429) ;;
      4[0-9][0-9])
        echo "CAN_ERROR: download of $3 failed with HTTP status ${status}" >&2
        return 1
        ;;
    esac
    if [ "$n" -ge "$DOWNLOAD_ATTEMPTS" ]; then
      echo "CAN_ERROR: download of $3 failed ${n} times" >&2
      return 1
    fi
    backoff "$n" "$3"
    n=$((n + 1))
  done
}
# The k3s installer downloads k3s itself and does not retry. It is run again only when it says a
# download failed; anything else (a wrong checksum, a service that does not start) fails at once.
install_k3s() { # install_k3s INSTALLER LOG
  local n=1
  until INSTALL_K3S_VERSION="$K3S_VERSION" sh "$1" 2>&1 | tee "$2"; do
    if [ "$n" -ge "$DOWNLOAD_ATTEMPTS" ] || ! grep -q 'Download failed' "$2"; then
      echo "CAN_ERROR: the k3s installer failed" >&2
      return 1
    fi
    backoff "$n" "k3s"
    n=$((n + 1))
  done
}

if [ "$(id -u)" -ne 0 ]; then
  echo "CAN_ERROR: must run as root" >&2
  exit 1
fi

step swap
mem_mb=$(awk '/^MemTotal:/ {print int($2/1024)}' /proc/meminfo)
if [ "$mem_mb" -lt 4096 ] && [ -z "$(swapon --show --noheadings)" ]; then
  if [ ! -f /swapfile ]; then
    fallocate -l "${SWAP_MB}M" /swapfile || dd if=/dev/zero of=/swapfile bs=1M count="$SWAP_MB" status=none
    chmod 600 /swapfile
    mkswap /swapfile >/dev/null
  fi
  swapon /swapfile
  grep -q '^/swapfile ' /etc/fstab || echo '/swapfile none swap sw 0 0' >> /etc/fstab
  echo 'vm.swappiness=10' > /etc/sysctl.d/90-can-swap.conf
  sysctl -q -p /etc/sysctl.d/90-can-swap.conf
fi

step firewall
if ! command -v ufw >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq
    apt-get install -y -qq ufw
  else
    warn "ufw is not available; configure the host firewall manually (allow 22, 80, 443, ${POD_CIDR}, ${SERVICE_CIDR})"
  fi
fi
if command -v ufw >/dev/null 2>&1; then
  ufw default deny incoming
  ufw default allow outgoing
  ufw default allow routed
{{- if .OperatorCIDR}}
  ufw allow from '{{.OperatorCIDR}}' to any port "$SSH_PORT" proto tcp
{{- else}}
  ufw allow "${SSH_PORT}/tcp"
{{- end}}
  ufw allow 80/tcp
  ufw allow 443/tcp
  # k3s needs pod and service traffic to reach the host (system pods use the API server). What
  # pods may actually reach is narrowed by the node-firewall step below.
  ufw allow from "$POD_CIDR"
  ufw allow from "$SERVICE_CIDR"
  ufw allow in on cni0
  ufw allow in on flannel.1
  # 6443 (k3s API) is not opened to the internet: can reaches it through an SSH tunnel.
  ufw --force enable
fi

step k3s-config
install -d -m 0755 /etc/rancher/k3s
rm -f /etc/rancher/k3s/config.yaml.??????   # leftovers of an interrupted earlier run
config_new=$(mktemp /etc/rancher/k3s/config.yaml.XXXXXX)
cat > "$config_new" <<'CAN_K3S_CONFIG'
node-name: {{.NodeName}}
write-kubeconfig-mode: "0600"
secrets-encryption: true
disable:
  - metrics-server
disable-cloud-controller: true
cluster-cidr: {{.PodCIDR}}
service-cidr: {{.ServiceCIDR}}
kubelet-arg:
  - fail-swap-on=false
CAN_K3S_CONFIG
chmod 0644 "$config_new"
mv "$config_new" /etc/rancher/k3s/config.yaml
config_new=''
install -d -m 0700 /var/lib/can
want_config=$(sha256sum /etc/rancher/k3s/config.yaml | awk '{print $1}')
applied_config=$(cat /var/lib/can/k3s-config.applied 2>/dev/null || true)
{{if .ImageTarballs}}
step images
install -d -m 0755 /var/lib/rancher/k3s/agent/images
fetch_image() {
  local name="$1" url="$2" sha="$3" dest tmp
  dest="/var/lib/rancher/k3s/agent/images/${name}"
  if [ -f "$dest" ] && echo "${sha}  ${dest}" | sha256sum -c --status -; then
    return 0
  fi
  tmp="${dest}.part"
  download "$tmp" "$url" "$name"
  echo "${sha}  ${tmp}" | sha256sum -c --status - || { rm -f "$tmp"; echo "CAN_ERROR: checksum mismatch for ${name}" >&2; return 1; }
  mv "$tmp" "$dest"
}
fetch_pids=()
{{- range .ImageTarballs}}
fetch_image '{{.Name}}' '{{.URL}}' '{{.SHA256}}' &
fetch_pids+=("$!")
{{- end}}
{{else}}
step images
# no image tarballs configured: containerd pulls images when first needed
install -d -m 0755 /var/lib/rancher/k3s/agent/images
fetch_pids=()
{{end}}
step k3s
current=$(k3s --version 2>/dev/null | awk 'NR==1 {print $3}' || true)
if [ "$current" != "$K3S_VERSION" ]; then
  # The installer script is downloaded over TLS but not hash-verified (the
  # version it installs is pinned, the script itself is not).
  installer=$(mktemp)
  download "$installer" https://get.k3s.io "the k3s installer"
  installer_log=$(mktemp)
  install_k3s "$installer" "$installer_log"
  rm -f "$installer" "$installer_log"
  installer=''
  installer_log=''
elif [ "$applied_config" != "$want_config" ]; then
  # Same version but config.yaml differs from what k3s last started with (or a
  # previous run died before recording it): restart so it takes effect.
  systemctl restart k3s
fi

for pid in ${fetch_pids[@]+"${fetch_pids[@]}"}; do
  wait "$pid"
done

step ready
for _ in $(seq 1 90); do
  nodes=$(k3s kubectl get nodes --no-headers 2>/dev/null || true)
  case "$nodes" in
    *" Ready"*) break ;;
  esac
  sleep 2
done
case "$(k3s kubectl get nodes --no-headers 2>/dev/null || true)" in
  *" Ready"*) ;;
  *) echo "CAN_ERROR: node did not become Ready" >&2; exit 1 ;;
esac

# Pod-to-node isolation (specs/038-node-isolation): NetworkPolicy does not cover it on k3s.
step node-firewall
if ! command -v nft >/dev/null 2>&1; then
  apt-get update -qq
  apt-get install -y -qq nftables
fi
install -d -m 0755 /etc/can/firewall
cat > /usr/local/sbin/can-firewall.new <<'CAN_FIREWALL_SCRIPT'
{{.FirewallScript}}CAN_FIREWALL_SCRIPT
chmod 0755 /usr/local/sbin/can-firewall.new
mv /usr/local/sbin/can-firewall.new /usr/local/sbin/can-firewall
/usr/local/sbin/can-firewall install || {
  echo "CAN_ERROR: node isolation is not installed. Fix the cause above, then run on the server: bash /usr/local/sbin/can-bootstrap.sh" >&2
  exit 1
}

echo "$want_config" > /var/lib/can/k3s-config.applied

step backup-dirs
# can-core (uid 65532, deploy/can-core/can-core.yaml volume can-dumps) writes its dumps here.
install -d -o 65532 -g 65532 -m 0700 /var/lib/can/dumps
install -d -m 0700 /etc/can/backup.d
cat > /etc/can/backup.d/README <<'CAN_BACKUP_README'
Credentials of the restic backup timer (docs/backup-restore.md); empty until backup is set up.
can-core writes its dumps to /var/lib/can/dumps.
CAN_BACKUP_README

step complete
echo "$K3S_VERSION" > /var/lib/can/bootstrap.done
echo "CAN_BOOTSTRAP_DONE ${K3S_VERSION}"
`))

// String forms used in docs and plan output.
func (o BootstrapOptions) String() string {
	return strings.TrimSpace(fmt.Sprintf("k3s %s node %s ssh %d", o.K3sVersion, o.NodeName, o.SSHPort))
}
