// Package localtime finds the time zone of the person using the panel.
//
// Browsers do not send their time zone, so a script on every page (login
// included) stores its IANA name in a cookie and the server renders with it.
package localtime

import (
	"net/http"
	"net/url"
	"time"
	_ "time/tzdata" // zone names must resolve on hosts without tzdata
)

// CookieName is the cookie with the browser's time zone, e.g. "Europe/Moscow"
const CookieName = "tz"

// FromRequest returns the browser's time zone, or nil when it is not known:
// no cookie yet, or a name that is not a time zone.
func FromRequest(r *http.Request) *time.Location {
	if r == nil {
		return nil
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return nil
	}
	name, err := url.QueryUnescape(c.Value)
	// "" and "Local" are valid for LoadLocation but mean the server's zone
	if err != nil || name == "" || name == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}

// OrUTC is FromRequest with UTC for an unknown time zone
func OrUTC(r *http.Request) *time.Location {
	if loc := FromRequest(r); loc != nil {
		return loc
	}
	return time.UTC
}
