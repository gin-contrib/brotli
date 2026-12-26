// Package brotli provides a Gin middleware that compresses responses with
// brotli, falling back to gzip for clients that do not accept brotli.
package brotli

import (
	"compress/gzip"
	"io"
	"net/http"
	"sync"

	andybrotli "github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
)

// encoder is implemented by both *andybrotli.Writer and *gzip.Writer.
type encoder interface {
	io.WriteCloser
	Flush() error
	Reset(w io.Writer)
}

// New returns a middleware that compresses responses with the encoding
// negotiated from the Accept-Encoding request header.
func New(opts ...Option) gin.HandlerFunc {
	cfg := &config{
		brotliLevel: defaultBrotliLevel,
		gzipLevel:   defaultGzipLevel,
		minLength:   defaultMinLength,
	}
	for _, opt := range opts {
		opt(cfg)
	}

	pools := map[string]*sync.Pool{
		encodingBrotli: {New: func() any {
			return andybrotli.NewWriterLevel(io.Discard, cfg.brotliLevel)
		}},
		encodingGzip: {New: func() any {
			// The level was validated by WithGzipLevel.
			w, _ := gzip.NewWriterLevel(io.Discard, cfg.gzipLevel)
			return w
		}},
	}

	return func(c *gin.Context) {
		// Once the headers are out there is nothing left to negotiate.
		if (cfg.skipper != nil && cfg.skipper(c)) || isUpgrade(c.Request) || c.Writer.Written() {
			c.Next()
			return
		}

		encoding := negotiate(c.Request.Header.Values("Accept-Encoding"))
		original := c.Writer
		w := &responseWriter{
			ResponseWriter: original,
			request:        c.Request,
			encoding:       encoding,
			pool:           pools[encoding],
			minLength:      cfg.minLength,
		}
		c.Writer = w

		completed := false
		defer func() {
			// Gin writes its default 404 and 405 bodies to c.Writer after the
			// middleware chain has returned, so the wrapper must be gone by then.
			c.Writer = original
			if completed {
				w.finish()
			} else {
				w.abort()
			}
		}()
		c.Next()
		completed = true
	}
}

func isUpgrade(r *http.Request) bool {
	return r.Header.Get("Upgrade") != "" && hasToken(r.Header.Values("Connection"), "upgrade")
}
