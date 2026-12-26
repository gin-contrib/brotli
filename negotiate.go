package brotli

import (
	"strconv"
	"strings"
)

const (
	encodingBrotli   = "br"
	encodingGzip     = "gzip"
	encodingIdentity = "identity"
)

// negotiate picks the content encoding for the given Accept-Encoding header
// values. It returns an empty string if the response must not be encoded.
func negotiate(acceptEncoding []string) string {
	weights := make(map[string]float64)
	for _, value := range acceptEncoding {
		for item := range strings.SplitSeq(value, ",") {
			name, params, _ := strings.Cut(item, ";")
			if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
				weights[name] = parseWeight(params)
			}
		}
	}

	weight := func(encoding string) float64 {
		if q, ok := weights[encoding]; ok {
			return q
		}
		return weights["*"]
	}

	encoding, best := encodingBrotli, weight(encodingBrotli)
	if q := weight(encodingGzip); q > best {
		encoding, best = encodingGzip, q
	}
	// identity only competes when the client ranks it explicitly.
	if best == 0 || weights[encodingIdentity] > best {
		return ""
	}
	return encoding
}

// parseWeight returns the q value in params, 1 if there is none, and 0 if it
// is malformed.
func parseWeight(params string) float64 {
	for param := range strings.SplitSeq(params, ";") {
		name, value, _ := strings.Cut(param, "=")
		if !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || !(q >= 0 && q <= 1) { // the negation also rejects NaN
			return 0
		}
		return q
	}
	return 1
}

// hasToken reports whether a comma-separated header contains token.
func hasToken(values []string, token string) bool {
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(item), token) {
				return true
			}
		}
	}
	return false
}
