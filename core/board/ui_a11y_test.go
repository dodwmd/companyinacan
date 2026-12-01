package board

// The static accessibility checklist of the module UIs (the same rules as core/equity).

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	reTag     = regexp.MustCompile(`(?s)<([a-zA-Z][a-zA-Z0-9]*)((?:\s+[^<>]*?)?)\s*/?>`)
	reAttr    = regexp.MustCompile(`([a-zA-Z:-]+)(?:="([^"]*)")?`)
	reHeading = regexp.MustCompile(`<h([1-6])[\s>]`)
	reStrip   = regexp.MustCompile(`(?s)<[^>]*>`)
)

// a11yProblems is a static checklist over one page, with the rules of the strict CSP.
func a11yProblems(html string) []string {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }
	type tag struct {
		name  string
		attrs map[string]string
		end   int
	}
	var tags []tag
	count, ids, labels := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, m := range reTag.FindAllStringSubmatchIndex(html, -1) {
		x := tag{name: strings.ToLower(html[m[2]:m[3]]), attrs: map[string]string{}, end: m[1]}
		for _, a := range reAttr.FindAllStringSubmatch(html[m[4]:m[5]], -1) {
			x.attrs[strings.ToLower(a[1])] = a[2]
		}
		tags = append(tags, x)
		count[x.name]++
		if id, ok := x.attrs["id"]; ok {
			if ids[id] {
				add("duplicate id %q", id)
			}
			ids[id] = true
		}
		if x.name == "label" {
			labels[x.attrs["for"]] = true
		}
	}
	text := func(x tag) string {
		rest := html[x.end:]
		i := strings.Index(rest, "</"+x.name)
		if i < 0 {
			return ""
		}
		return strings.TrimSpace(reStrip.ReplaceAllString(rest[:i], ""))
	}
	if !strings.HasPrefix(strings.ToLower(html), "<!doctype html>") || !strings.Contains(html, `<html lang="`) || !strings.Contains(html, `name="viewport"`) {
		add("doctype, lang or viewport missing")
	}
	if count["h1"] != 1 || count["main"] != 1 || count["header"] != 1 || count["footer"] != 1 || !strings.Contains(html, `href="#main"`) {
		add("want one h1, main, header, footer and a skip link; h1=%d main=%d", count["h1"], count["main"])
	}
	if count["script"] > 0 || count["style"] > 0 {
		add("script or style element")
	}
	last := 0
	for _, m := range reHeading.FindAllStringSubmatch(html, -1) {
		n, _ := strconv.Atoi(m[1])
		if last != 0 && n > last+1 {
			add("heading level skips from h%d to h%d", last, n)
		}
		last = n
	}
	for _, x := range tags {
		if x.attrs["style"] != "" {
			add("inline style on %s", x.name)
		}
		switch x.name {
		case "nav":
			if x.attrs["aria-label"] == "" {
				add("nav without a label")
			}
		case "input", "select", "textarea":
			if x.attrs["type"] == "hidden" {
				continue
			}
			if id := x.attrs["id"]; id == "" || !labels[id] {
				add("%s name=%q has no label", x.name, x.attrs["name"])
			}
		case "button":
			if text(x) == "" {
				add("button without a name")
			}
		case "a":
			if x.attrs["href"] == "" || text(x) == "" {
				add("link %q without target or text", x.attrs["href"])
			}
		case "th":
			if x.attrs["scope"] == "" {
				add("th without scope")
			}
		case "table":
			rest := html[x.end:]
			if j := strings.Index(rest, "</table>"); j < 0 || !strings.Contains(rest[:j], "<caption") {
				add("table without caption")
			}
		case "form":
			if x.attrs["method"] == "post" {
				j := strings.Index(html[x.end:], "</form>")
				if j < 0 || !strings.Contains(html[x.end:x.end+j], `name="csrf"`) {
					add("post form %q without csrf", x.attrs["action"])
				}
			}
		}
	}
	for l := range labels {
		if !ids[l] {
			add("label for=%q points at nothing", l)
		}
	}
	return p
}

func lum(hex string) float64 {
	var c [3]float64
	for i := range 3 {
		v, _ := strconv.ParseUint(hex[1+i*2:3+i*2], 16, 8)
		f := float64(v) / 255
		if f <= 0.03928 {
			c[i] = f / 12.92
		} else {
			c[i] = math.Pow((f+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}
