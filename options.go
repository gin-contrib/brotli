package brotli

import (
	"compress/gzip"
	"fmt"

	andybrotli "github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
)

const (
	defaultBrotliLevel = 4
	defaultGzipLevel   = gzip.DefaultCompression
	defaultMinLength   = 1024
)

// Option configures the middleware.
type Option func(*config)

type config struct {
	brotliLevel int
	gzipLevel   int
	minLength   int
	skipper     func(*gin.Context) bool
}

// WithBrotliLevel sets the brotli compression level, from 0 (fastest) to 11
// (smallest). The default is 4. It panics if level is out of range.
func WithBrotliLevel(level int) Option {
	if level < andybrotli.BestSpeed || level > andybrotli.BestCompression {
		panic(fmt.Sprintf("brotli: invalid brotli level: %d", level))
	}
	return func(cfg *config) {
		cfg.brotliLevel = level
	}
}

// WithGzipLevel sets the level of the gzip fallback. It accepts the levels of
// compress/gzip and defaults to gzip.DefaultCompression. It panics if level is
// out of range.
func WithGzipLevel(level int) Option {
	if level < gzip.HuffmanOnly || level > gzip.BestCompression {
		panic(fmt.Sprintf("brotli: invalid gzip level: %d", level))
	}
	return func(cfg *config) {
		cfg.gzipLevel = level
	}
}

// WithMinLength sets the minimum length, in bytes of the uncompressed body, a
// response must have to be compressed. The default is 1024; 0 removes the
// threshold. It panics if length is negative.
func WithMinLength(length int) Option {
	if length < 0 {
		panic(fmt.Sprintf("brotli: invalid minimum length: %d", length))
	}
	return func(cfg *config) {
		cfg.minLength = length
	}
}

// WithSkipper sets a function that reports whether the middleware must leave a
// request alone. Skipped responses are not compressed and get no Vary header,
// so a skipper that depends on request headers must set Vary itself.
func WithSkipper(skipper func(c *gin.Context) bool) Option {
	return func(cfg *config) {
		cfg.skipper = skipper
	}
}
