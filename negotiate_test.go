package brotli

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNegotiate(t *testing.T) {
	tests := []struct {
		name   string
		accept []string
		want   string
	}{
		{"no header", nil, ""},
		{"empty header", []string{""}, ""},
		{"browser", []string{"gzip, deflate, br, zstd"}, "br"},
		{"gzip only", []string{"gzip"}, "gzip"},
		{"unsupported only", []string{"deflate, zstd"}, ""},
		{"case insensitive", []string{"GZIP;Q=0.5, BR"}, "br"},
		{"multiple lines", []string{"gzip", "br"}, "br"},
		{"highest q wins", []string{"br;q=0.5, gzip;q=0.8"}, "gzip"},
		{"tie prefers br", []string{"gzip;q=0.8, br;q=0.8"}, "br"},
		{"br rejected", []string{"br;q=0, gzip"}, "gzip"},
		{"gzip rejected", []string{"gzip;q=0"}, ""},
		{"all rejected", []string{"br;q=0.0, gzip;q=0.000"}, ""},
		{"wildcard", []string{"*"}, "br"},
		{"wildcard without br", []string{"br;q=0, *"}, "gzip"},
		{"wildcard rejected", []string{"*;q=0"}, ""},
		{"gzip with wildcard rejected", []string{"gzip, *;q=0"}, "gzip"},
		{"wildcard outranks explicit", []string{"br;q=0.1, *;q=0.5"}, "gzip"},
		{"spaces around q", []string{"br ; q = 0 , gzip ; q=1"}, "gzip"},
		{"malformed q", []string{"br;q=abc, gzip;q=0.1"}, "gzip"},
		{"out of range q", []string{"br;q=2, gzip;q=NaN"}, ""},
		{"identity alone", []string{"identity"}, ""},
		{"identity preferred", []string{"identity, br;q=0.5"}, ""},
		{"identity tie", []string{"identity, br"}, "br"},
		{"substring is not a match", []string{"brx, xgzip"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, negotiate(tt.accept))
		})
	}
}
