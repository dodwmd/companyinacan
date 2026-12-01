package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dodwmd/companyinacan/core/canbin"
)

// What `can up` and `can upgrade` record on the can-core Deployment about the `can` that deployed
// it (specs/078-can-upgrade). Annotations of the Deployment, not of the pod template: writing them
// restarts nothing.
const (
	annVersion = "can.dev/installed-version"
	annCommit  = "can.dev/installed-commit"
	// annSchema is a high-water mark: can-core's database migrations only go forward, so deploying
	// an older build never lowers it.
	annSchema = "can.dev/schema-high"
)

// Stamp identifies a platform build: the `can` that deploys it and the highest can-core database
// migration that `can` knows. The zero value means nothing is known.
type Stamp struct {
	Version string `json:"version,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Schema  int    `json:"schema,omitempty"`
}

func (s Stamp) build() canbin.Build { return canbin.Build{Version: s.Version, Commit: s.Commit} }

// Name is the build's version and commit.
func (s Stamp) Name() string { return s.build().String() }

// Recorded reports whether anything is known about the build.
func (s Stamp) Recorded() bool { return s.Version != "" || s.Commit != "" || s.Schema != 0 }

func (s Stamp) String() string {
	if !s.Recorded() {
		return "not recorded"
	}
	return fmt.Sprintf("%s, database schema %d", s.build(), s.Schema)
}

func (s Stamp) annotations() map[string]string {
	return map[string]string{annVersion: s.Version, annCommit: s.Commit, annSchema: strconv.Itoa(s.Schema)}
}

func stampFrom(ann map[string]string) Stamp {
	n, err := strconv.Atoi(ann[annSchema])
	if err != nil || n < 0 {
		n = 0
	}
	return Stamp{Version: ann[annVersion], Commit: ann[annCommit], Schema: n}
}

// Only release tags can be put in order. `git describe` output (v1.2.3-4-gabc, -dirty) and "dev"
// cannot: as semantic versions they would sort before the release they come after.
var reRelease = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})(?:-rc\.(\d{1,6}))?$`)

func releaseOf(v string) ([4]int, bool) {
	var out [4]int
	m := reRelease.FindStringSubmatch(v)
	if m == nil {
		return out, false
	}
	for i := range 3 {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	out[3] = 1 << 30 // a release comes after its candidates
	if m[4] != "" {
		out[3], _ = strconv.Atoi(m[4])
	}
	return out, true
}

// IsRelease reports whether v is a release or release-candidate version.
func IsRelease(v string) bool { _, ok := releaseOf(v); return ok }

// Direction says whether going from the installed build to target is allowed. downgrade, when
// not empty, is why it must be refused; unknown is why it cannot be told whether it goes forward.
// Both empty: the same build, or a newer release.
func Direction(installed, target Stamp) (downgrade, unknown string) {
	if installed.Schema > target.Schema {
		return fmt.Sprintf("can-core's database has had migration %d, and this can knows only %d: an older can-core must not run on it (migrations are forward-only)", installed.Schema, target.Schema), ""
	}
	if installed.Version == "" && installed.Commit == "" {
		return "", "the server has no record of which build is installed (it was installed by an older can, or restored)"
	}
	a, aok := releaseOf(installed.Version)
	b, bok := releaseOf(target.Version)
	if aok && bok {
		for i := range a {
			if a[i] > b[i] {
				return fmt.Sprintf("the server has %s, which is newer than this can (%s)", installed.Version, target.Version), ""
			}
			if a[i] < b[i] {
				break
			}
		}
		return "", ""
	}
	if canbin.Compare(installed.build(), target.build()) == canbin.Same {
		return "", ""
	}
	return "", fmt.Sprintf("%s and %s are not both release versions, so which is newer cannot be told", installed.build(), target.build())
}

// stampCore adds the stamp to the can-core Deployment.
func stampCore(dep map[string]any, s *Stamp) {
	if s == nil {
		return
	}
	ann := dig(dep, "metadata", "annotations")
	for k, v := range s.annotations() {
		ann[k] = v
	}
}

// withHighWater returns the stamp to write: r.o.Stamp with the schema mark the server already has,
// when that is higher.
func (r *runner) withHighWater(ctx context.Context) (*Stamp, error) {
	if r.o.Stamp == nil {
		return nil, nil
	}
	out, err := r.kube(ctx, nil, "-n", SystemNS, "get", "deploy", "can-core", "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("read what is installed: %w", err)
	}
	s := *r.o.Stamp
	if strings.TrimSpace(out) == "" {
		return &s, nil
	}
	var d struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		return nil, errors.New("read what is installed: the can-core Deployment is not readable")
	}
	if old := stampFrom(d.Metadata.Annotations); old.Schema > s.Schema {
		r.res.Warnings = append(r.res.Warnings, fmt.Sprintf("THIS CAN IS OLDER than one that ran on this server before: the database has had migration %d and this can knows %d. Migrations are forward-only; check that can-core works, and see docs/upgrading.md", old.Schema, s.Schema))
		s.Schema = old.Schema
	}
	return &s, nil
}
