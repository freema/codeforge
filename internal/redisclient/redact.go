package redisclient

import "net/url"

// RedactURL returns a Redis URL that is safe to log: scheme, host and database
// only. Credentials and query parameters (which can also carry a password) are
// dropped.
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "(unparseable redis url)"
	}
	safe := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	return safe.String()
}
