package storage

import (
	"fmt"
	"net/url"
)

// ParseGatewayOrigin validates the origin properties shared by gateway clients and stored
// worker-pool server addresses. Callers retain their own path and host rules.
func ParseGatewayOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid HTTP(S) gateway origin")
	}
	return u, nil
}
