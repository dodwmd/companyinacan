//go:build browser

package browser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// command is an action that sends a DevTools command to the tab and drops its result.
func command[P, R any](cmd cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, cmd, params)
		return err
	})
}

// into is an action that stores the value of a in dst.
func into[T any](dst *T, a chromedp.Action[T]) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		v, err := a(ctx, t)
		if err == nil {
			*dst = v
		}
		return err
	})
}

// cookiesFor returns the cookies the browser would send to the address.
func cookiesFor(s *session, address string) []*network.Cookie {
	s.t.Helper()
	var got network.GetCookiesResult
	s.run(into(&got, func(ctx context.Context, t *chromedp.Target) (network.GetCookiesResult, error) {
		return cdp.Call(ctx, t, network.GetCookies, network.GetCookiesParams{URLs: []string{address}})
	}))
	return got.Cookies
}

// downloadAddress opens an address that answers with a file.
func downloadAddress(s *session, address string) (string, []byte) {
	s.t.Helper()
	s.run(command(page.Navigate, page.NavigateParams{URL: address}))
	end := time.After(15 * time.Second)
	for {
		select {
		case guid := <-s.done:
			b, err := os.ReadFile(filepath.Join(s.dir, guid)) //nolint:gosec // our own temporary directory
			if err != nil {
				continue // another session's download
			}
			s.drain()
			return guid, b
		case <-end:
			s.screenshot()
			s.t.Fatalf("no download from %s: %.400s %s", redact(address), s.text(), strings.Join(s.drain(), "\n"))
			return "", nil
		}
	}
}

// projectKey derives a work project key (upper-case letters) from the run's suffix.
func projectKey(u string) string {
	return "B" + strings.ToUpper(strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r + 17 // digits become letters
		}
		return r
	}, u[len(u)-5:]))
}
