package board

// A model of what a browser does with the pages' forms, so the tests post exactly what a person's
// browser would: the fields the form has (hidden ones included), the values it pre-fills, an
// unticked box left out, textarea lines ending in CR LF, and a refusal to send a form that the
// browser's own validation would stop (required, type, pattern, min, max, maxlength, options).
// The real browser runs are test/browser/board_test.go.

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	reForm    = regexp.MustCompile(`(?s)<form([^>]*)>(.*?)</form>`)
	reControl = regexp.MustCompile(`(?s)<input([^>]*)>|<textarea([^>]*)>(.*?)</textarea>|<select([^>]*)>(.*?)</select>`)
	reOption  = regexp.MustCompile(`(?s)<option([^>]*)>(.*?)</option>`)
	reAttrs   = regexp.MustCompile(`([a-zA-Z_-]+)(?:="([^"]*)")?`)
)

func attrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range reAttrs.FindAllStringSubmatch(s, -1) {
		m[a[1]] = html.UnescapeString(a[2])
	}
	return m
}

type control struct {
	attrs   map[string]string
	tag     string
	value   string
	options []string
	checked bool
}

type htmlForm struct {
	method, action string
	controls       []*control
}

func parseForms(page string) []htmlForm {
	var out []htmlForm
	for _, f := range reForm.FindAllStringSubmatch(page, -1) {
		a := attrs(f[1])
		hf := htmlForm{method: strings.ToUpper(a["method"]), action: a["action"]}
		for _, c := range reControl.FindAllStringSubmatch(f[2], -1) {
			switch {
			case strings.HasPrefix(c[0], "<input"):
				x := &control{attrs: attrs(c[1]), tag: "input"}
				x.value = x.attrs["value"]
				_, x.checked = x.attrs["checked"]
				hf.controls = append(hf.controls, x)
			case strings.HasPrefix(c[0], "<textarea"):
				x := &control{attrs: attrs(c[2]), tag: "textarea", value: strings.TrimPrefix(html.UnescapeString(c[3]), "\n")}
				hf.controls = append(hf.controls, x)
			default:
				x := &control{attrs: attrs(c[4]), tag: "select"}
				selected := false
				for i, o := range reOption.FindAllStringSubmatch(c[5], -1) {
					oa := attrs(o[1])
					v, has := oa["value"]
					if !has {
						v = strings.TrimSpace(html.UnescapeString(o[2]))
					}
					x.options = append(x.options, v)
					if _, sel := oa["selected"]; sel || (i == 0 && !selected) {
						x.value, selected = v, selected || sel
					}
				}
				hf.controls = append(hf.controls, x)
			}
		}
		out = append(out, hf)
	}
	return out
}

// fill sets what a person would set, then returns what the browser would send, or why it would not.
func (f htmlForm) fill(set map[string]string) (url.Values, error) {
	used := map[string]bool{}
	for _, c := range f.controls {
		name := c.attrs["name"]
		v, ok := set[name]
		if !ok {
			continue
		}
		switch typ := c.attrs["type"]; {
		case typ == "hidden":
			continue
		case typ == "checkbox":
			c.checked = v != ""
		case typ == "radio":
			c.checked = c.value == v
			used[name] = used[name] || c.checked
			continue
		case c.tag == "select":
			if !slices.Contains(c.options, v) {
				return nil, fmt.Errorf("%s: %q is not offered (%v)", name, v, c.options)
			}
			c.value = v
		default:
			c.value = v
		}
		used[name] = true
	}
	for name := range set {
		if !used[name] {
			return nil, fmt.Errorf("the form %s has no field a person can set called %q", f.action, name)
		}
	}
	out := url.Values{}
	radios := map[string]bool{} // required radio groups
	for _, c := range f.controls {
		name, typ := c.attrs["name"], c.attrs["type"]
		_, required := c.attrs["required"]
		if name == "" || typ == "submit" {
			continue
		}
		if typ == "checkbox" || typ == "radio" {
			if typ == "radio" && required {
				radios[name] = true
			}
			if c.checked {
				out.Add(name, c.value)
			} else if required && typ == "checkbox" {
				return nil, fmt.Errorf("%s must be ticked", name)
			}
			continue
		}
		v := c.value
		if required && v == "" {
			return nil, fmt.Errorf("%s is required", name)
		}
		if v != "" {
			if n, err := strconv.Atoi(c.attrs["maxlength"]); err == nil && utf8.RuneCountInString(v) > n {
				return nil, fmt.Errorf("%s is longer than %d", name, n)
			}
			switch typ {
			case "date":
				if _, err := time.Parse(dateLayout, v); err != nil {
					return nil, fmt.Errorf("%s: %q is not a date", name, v)
				}
				if maxDay := c.attrs["max"]; maxDay != "" && v > maxDay {
					return nil, fmt.Errorf("%s is after %s", name, maxDay)
				}
			case "time":
				if _, err := time.Parse("15:04", v); err != nil {
					return nil, fmt.Errorf("%s: %q is not a time", name, v)
				}
			case "number":
				n, err := strconv.Atoi(v)
				if err != nil {
					return nil, fmt.Errorf("%s: %q is not a number", name, v)
				}
				if m, err := strconv.Atoi(c.attrs["min"]); err == nil && n < m {
					return nil, fmt.Errorf("%s is below %d", name, m)
				}
				if m, err := strconv.Atoi(c.attrs["max"]); err == nil && n > m {
					return nil, fmt.Errorf("%s is above %d", name, m)
				}
			case "email":
				if !strings.Contains(v, "@") {
					return nil, fmt.Errorf("%s is not an address", name)
				}
			}
			if p := c.attrs["pattern"]; p != "" && !regexp.MustCompile("^(?:"+p+")$").MatchString(v) {
				return nil, fmt.Errorf("%s does not match %s", name, p)
			}
		}
		if c.tag == "textarea" {
			v = strings.ReplaceAll(v, "\n", "\r\n")
		}
		out.Add(name, v)
	}
	for name := range radios {
		if out.Get(name) == "" {
			return nil, fmt.Errorf("choose one of %s", name)
		}
	}
	return out, nil
}

// client is one browser: its cookies and the token it signed in with.
type client struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]string
	token   string
}

func (c *client) do(method, path string, form url.Values, hdr ...string) *httptest.ResponseRecorder {
	c.t.Helper()
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if method == http.MethodPost {
		// what a browser sends for a form of a page with Referrer-Policy: no-referrer
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Origin", "null")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	r.RemoteAddr = "192.0.2.7:4000"
	for k, v := range c.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	for _, ck := range w.Result().Cookies() {
		if ck.MaxAge < 0 || ck.Value == "" {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck.Value
		}
	}
	return w
}

func (c *client) get(path string, want int) string {
	c.t.Helper()
	w := c.do(http.MethodGet, path, nil)
	if w.Code != want {
		c.t.Fatalf("GET %s: %d, want %d: %s", path, w.Code, want, textOf(w.Body.String()))
	}
	return w.Body.String()
}

func textOf(page string) string {
	if i := strings.Index(page, "<main"); i >= 0 {
		page = page[i:]
	}
	s := strings.Join(strings.Fields(regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(page, " ")), " ")
	return s[:min(len(s), 600)]
}

// form finds the form on the page at from with this action; which chooses among several.
func (c *client) form(from, action string, which ...string) htmlForm {
	c.t.Helper()
	page := c.get(from, http.StatusOK)
	var found []htmlForm
next:
	for _, f := range parseForms(page) {
		if f.action != action || f.method != http.MethodPost {
			continue
		}
		for _, v := range which {
			if !slices.ContainsFunc(f.controls, func(x *control) bool { return x.value == v }) {
				continue next
			}
		}
		found = append(found, f)
	}
	if len(found) == 0 {
		c.t.Fatalf("no form %s on %s: %s", action, from, textOf(page))
	}
	return found[0]
}

func (c *client) offers(from, action string) bool {
	c.t.Helper()
	return slices.ContainsFunc(parseForms(c.get(from, http.StatusOK)), func(f htmlForm) bool { return f.action == action && f.method == http.MethodPost })
}

// submit fills in a form as a person would and presses its button. A step-up on the form is
// completed with the token the browser signed in with unless set says otherwise.
func (c *client) submit(f htmlForm, want int, set map[string]string) *httptest.ResponseRecorder {
	c.t.Helper()
	if set == nil {
		set = map[string]string{}
	}
	for _, x := range f.controls {
		switch x.attrs["name"] {
		case "confirm":
			if _, ok := set["confirm"]; !ok {
				set["confirm"] = "yes"
			}
		case "token":
			if _, ok := set["token"]; !ok {
				set["token"] = c.token
			}
		}
	}
	v, err := f.fill(set)
	if err != nil {
		c.t.Fatalf("the browser would not send %s: %v", f.action, err)
	}
	w := c.do(http.MethodPost, f.action, v)
	if w.Code != want {
		c.t.Fatalf("POST %s: %d, want %d: %s", f.action, w.Code, want, textOf(w.Body.String()))
	}
	return w
}

// send is form and submit for a successful post; it returns where the browser is sent.
func (c *client) send(from, action string, set map[string]string) string {
	c.t.Helper()
	w := c.submit(c.form(from, action), http.StatusSeeOther, set)
	to, _, _ := strings.Cut(w.Header().Get("Location"), "?")
	return to
}

func TestFormModelRefusesWhatABrowserWould(t *testing.T) {
	f := parseForms(`<form method="post" action="/x"><input type="hidden" name="csrf" value="c"><input name="a" required><input type="date" name="d" max="2026-01-01">
<input type="checkbox" name="b" value="yes"><textarea name="t">` + "\n" + `one
two</textarea><select name="s"><option value="">none</option><option value="v" selected>V</option></select></form>`)[0]
	if _, err := f.fill(nil); err == nil {
		t.Error("an empty required field was sent")
	}
	if _, err := f.fill(map[string]string{"a": "x", "d": "2027-01-01"}); err == nil {
		t.Error("a date after max was sent")
	}
	if _, err := f.fill(map[string]string{"a": "x", "d": "", "nope": "1"}); err == nil {
		t.Error("a field the form does not have was set")
	}
	v, err := f.fill(map[string]string{"a": "x", "d": ""})
	if err != nil || v.Encode() != "a=x&csrf=c&d=&s=v&t=one%0D%0Atwo" {
		t.Errorf("%v %q", err, v.Encode())
	}
}
