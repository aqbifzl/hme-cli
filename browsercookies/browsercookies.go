// Package browsercookies extracts session cookies directly from a locally
// installed browser's cookie store, mirroring yt-dlp's --cookies-from-browser
// feature (see https://github.com/yt-dlp/yt-dlp/blob/master/yt_dlp/cookies.py).
package browsercookies

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/browserutils/kooky"

	_ "github.com/browserutils/kooky/browser/brave"
	_ "github.com/browserutils/kooky/browser/chrome"
	_ "github.com/browserutils/kooky/browser/chromium"
	_ "github.com/browserutils/kooky/browser/edge"
	_ "github.com/browserutils/kooky/browser/firefox"
	_ "github.com/browserutils/kooky/browser/opera"
	_ "github.com/browserutils/kooky/browser/safari"
)

// SupportedBrowsers lists the browser identifiers accepted by
// --cookies-from-browser and the fetch-cookies command.
var SupportedBrowsers = []string{"brave", "chrome", "chromium", "edge", "firefox", "opera", "safari"}

func IsSupported(browser string) bool {
	for _, b := range SupportedBrowsers {
		if b == browser {
			return true
		}
	}
	return false
}

// Extract reads cookies for domain (and its subdomains) out of browser's local
// cookie store and returns them as a single "name=value; name2=value2" Cookie
// header, the same format expected in the cookies.txt file.
//
// If the browser has multiple profiles with matching cookies (e.g. several
// Chrome profiles), the profile with the most recently created matching
// cookie is used and a note is printed to stderr.
func Extract(ctx context.Context, browser, domain string) (string, error) {
	if !IsSupported(browser) {
		return "", fmt.Errorf("unsupported browser %q, supported: %s", browser, strings.Join(SupportedBrowsers, ", "))
	}

	type profileCookies struct {
		profile string
		cookies []*kooky.Cookie
		latest  time.Time
	}

	// A single browser profile can be backed by several cookie stores, e.g.
	// Firefox keeps persistent cookies in cookies.sqlite and session cookies
	// in sessionstore-backups/recovery.jsonlz4. Merge them per profile.
	byProfile := make(map[string]*profileCookies)
	var lastErr error

	for store := range kooky.TraverseCookieStores(ctx).OnlyCookieStores() {
		if store.Browser() != browser {
			store.Close()
			continue
		}

		pc, ok := byProfile[store.Profile()]
		if !ok {
			pc = &profileCookies{profile: store.Profile()}
			byProfile[store.Profile()] = pc
		}
		for cookie, err := range store.TraverseCookies(notExpired, kooky.DomainHasSuffix(domain)) {
			if err != nil {
				lastErr = err
				continue
			}
			pc.cookies = append(pc.cookies, cookie)
			if cookie.Creation.After(pc.latest) {
				pc.latest = cookie.Creation
			}
		}
		store.Close()
	}

	var profiles []*profileCookies
	for _, pc := range byProfile {
		if len(pc.cookies) > 0 {
			profiles = append(profiles, pc)
		}
	}

	if len(profiles) == 0 {
		if lastErr != nil {
			return "", fmt.Errorf("no %s cookies found in %s: %w", domain, browser, lastErr)
		}
		return "", fmt.Errorf("no %s cookies found in %s (make sure you're logged in to icloud.com there)", domain, browser)
	}

	sort.Slice(profiles, func(i, j int) bool { return profiles[i].latest.After(profiles[j].latest) })
	chosen := profiles[0]

	if len(profiles) > 1 {
		fmt.Fprintf(os.Stderr, "note: found %s cookies in %d %s profiles, using the most recently used one (%q)\n",
			domain, len(profiles), browser, chosen.profile)
	}

	return cookieHeader(chosen.cookies), nil
}

// notExpired keeps session cookies and cookies that haven't expired yet.
//
// kooky.Valid is deliberately not used: it also runs net/http's
// Cookie.Valid(), which rejects values containing '"'. iCloud's auth cookies
// (X-APPLE-WEBAUTH-TOKEN, X-APPLE-DS-WEB-SESSION-TOKEN, ...) are quoted, so
// kooky.Valid silently drops every one of them.
var notExpired = kooky.FilterFunc(func(c *kooky.Cookie) bool {
	return c != nil && (c.Expires.IsZero() || c.Expires.After(time.Now()))
})

// cookieHeader collapses cookies into a "name=value; ..." header string,
// keeping only the most specific (longest domain) match per cookie name,
// breaking ties by most recent creation time.
func cookieHeader(cookies []*kooky.Cookie) string {
	byName := make(map[string]*kooky.Cookie, len(cookies))
	for _, c := range cookies {
		existing, ok := byName[c.Name]
		if !ok ||
			len(c.Domain) > len(existing.Domain) ||
			(len(c.Domain) == len(existing.Domain) && c.Creation.After(existing.Creation)) {
			byName[c.Name] = c
		}
	}

	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	for i, name := range names {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(byName[name].Value)
	}

	return b.String()
}
