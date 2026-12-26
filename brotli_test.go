package brotli

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	andybrotli "github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

// newRouter returns an engine with one route, GET and HEAD /, behind the middleware.
func newRouter(handler gin.HandlerFunc, opts ...Option) *gin.Engine {
	r := gin.New()
	r.Use(New(opts...))
	r.GET("/", handler)
	r.HEAD("/", handler)
	return r
}

func newRequest(t testing.TB, method, target, accept string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, nil)
	require.NoError(t, err)
	if accept != "" {
		req.Header.Set("Accept-Encoding", accept)
	}
	return req
}

func serve(t testing.TB, h http.Handler, accept string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", accept))
	return w
}

func decode(encoding string, body io.Reader) ([]byte, error) {
	switch encoding {
	case "br":
		return io.ReadAll(andybrotli.NewReader(body))
	case "gzip":
		r, err := gzip.NewReader(body)
		if err != nil {
			return nil, err
		}
		return io.ReadAll(r)
	default:
		return io.ReadAll(body)
	}
}

func assertBody(t testing.TB, w *httptest.ResponseRecorder, encoding, want string) {
	t.Helper()
	assert.Equal(t, encoding, w.Header().Get("Content-Encoding"))
	got, err := decode(encoding, w.Body)
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
}

func text(body string) gin.HandlerFunc {
	return func(c *gin.Context) { c.String(http.StatusOK, body) }
}

func TestCompressesWithNegotiatedEncoding(t *testing.T) {
	body := strings.Repeat("hello ", 1000)
	for _, tt := range []struct{ accept, encoding string }{
		{"gzip, deflate, br", "br"},
		{"br;q=0, gzip", "gzip"},
		{"deflate", ""},
		{"", ""},
	} {
		t.Run(tt.accept, func(t *testing.T) {
			w := serve(t, newRouter(text(body)), tt.accept)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
			assert.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"))
			if tt.encoding != "" {
				assert.Less(t, w.Body.Len(), len(body))
			}
			assertBody(t, w, tt.encoding, body)
		})
	}
}

func TestLevels(t *testing.T) {
	body := strings.Repeat("hello ", 1000)
	for _, level := range []int{0, 4, 11} {
		assertBody(t, serve(t, newRouter(text(body), WithBrotliLevel(level)), "br"), "br", body)
	}
	for _, level := range []int{gzip.HuffmanOnly, gzip.DefaultCompression, gzip.NoCompression, gzip.BestCompression} {
		assertBody(t, serve(t, newRouter(text(body), WithGzipLevel(level)), "gzip"), "gzip", body)
	}
}

func TestInvalidOptionsPanic(t *testing.T) {
	assert.Panics(t, func() { WithBrotliLevel(-1) })
	assert.Panics(t, func() { WithBrotliLevel(12) })
	assert.Panics(t, func() { WithGzipLevel(-3) })
	assert.Panics(t, func() { WithGzipLevel(10) })
	assert.Panics(t, func() { WithMinLength(-1) })
}

func TestMinLength(t *testing.T) {
	tests := []struct {
		name     string
		opts     []Option
		length   int
		encoding string
	}{
		{"default below", nil, 1023, ""},
		{"default at", nil, 1024, "br"},
		{"custom below", []Option{WithMinLength(100)}, 99, ""},
		{"custom at", []Option{WithMinLength(100)}, 100, "br"},
		{"zero", []Option{WithMinLength(0)}, 1, "br"},
		{"zero with empty body", []Option{WithMinLength(0)}, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Repeat("a", tt.length)
			w := serve(t, newRouter(text(body), tt.opts...), "br")
			assertBody(t, w, tt.encoding, body)
			assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
		})
		t.Run(tt.name+" with Content-Length", func(t *testing.T) {
			body := strings.Repeat("a", tt.length)
			w := serve(t, newRouter(func(c *gin.Context) {
				c.Header("Content-Length", strconv.Itoa(tt.length))
				c.String(http.StatusOK, body)
			}, tt.opts...), "br")
			assertBody(t, w, tt.encoding, body)
			if tt.encoding != "" {
				assert.Empty(t, w.Header().Get("Content-Length"))
			}
		})
	}
}

func TestMinLengthAccumulatesWrites(t *testing.T) {
	for _, tt := range []struct {
		writes   int
		encoding string
	}{{9, ""}, {10, "br"}, {25, "br"}} {
		w := serve(t, newRouter(func(c *gin.Context) {
			c.Header("Content-Type", "text/plain")
			for i := range tt.writes {
				var n int
				var err error
				if i%2 == 0 {
					n, err = c.Writer.Write([]byte("0123456789"))
				} else {
					n, err = c.Writer.WriteString("0123456789")
				}
				require.NoError(t, err)
				assert.Equal(t, 10, n)
			}
		}, WithMinLength(100)), "br")
		assertBody(t, w, tt.encoding, strings.Repeat("0123456789", tt.writes))
	}
}

func TestMinLengthPerGroup(t *testing.T) {
	body := strings.Repeat("a", 500)
	r := gin.New()
	r.Group("/low", New(WithMinLength(100))).GET("", text(body))
	r.Group("/high", New(WithMinLength(1000))).GET("", text(body))
	for path, encoding := range map[string]string{"/low": "br", "/high": ""} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, newRequest(t, http.MethodGet, path, "br"))
		assertBody(t, w, encoding, body)
	}
}

func TestSkipsRequest(t *testing.T) {
	body := strings.Repeat("a", 2000)
	t.Run("skipper", func(t *testing.T) {
		w := serve(t, newRouter(text(body), WithSkipper(func(c *gin.Context) bool {
			return c.Request.URL.Path == "/"
		})), "br")
		assertBody(t, w, "", body)
		assert.Empty(t, w.Header().Values("Vary"))
	})
	t.Run("skipper not matching", func(t *testing.T) {
		never := func(*gin.Context) bool { return false }
		w := serve(t, newRouter(text(body), WithSkipper(never)), "br")
		assertBody(t, w, "br", body)
	})
	t.Run("upgrade", func(t *testing.T) {
		req := newRequest(t, http.MethodGet, "/", "br")
		req.Header.Set("Connection", "keep-alive, Upgrade")
		req.Header.Set("Upgrade", "websocket")
		w := httptest.NewRecorder()
		newRouter(text(body)).ServeHTTP(w, req)
		assertBody(t, w, "", body)
		assert.Empty(t, w.Header().Values("Vary"))
	})
	t.Run("headers already sent", func(t *testing.T) {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Writer.WriteHeaderNow() }, New())
		r.GET("/", text(body))
		assertBody(t, serve(t, r, "br"), "", body)
	})
}

func TestStatusCodes(t *testing.T) {
	body := strings.Repeat("a", 2000)
	for status, encoding := range map[int]string{
		http.StatusOK:                  "br",
		http.StatusCreated:             "br",
		http.StatusPartialContent:      "",
		http.StatusNotFound:            "br",
		http.StatusInternalServerError: "br",
	} {
		w := serve(t, newRouter(func(c *gin.Context) { c.String(status, body) }), "br")
		assert.Equal(t, status, w.Code)
		assertBody(t, w, encoding, body)
	}
	for _, status := range []int{
		http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusResetContent, http.StatusNotModified,
	} {
		w := &responseWriter{ResponseWriter: newGinWriter(httptest.NewRecorder()), encoding: "br"}
		w.WriteHeader(status)
		assert.False(t, w.allowed(), status)
	}
}

func TestDoesNotCompress(t *testing.T) {
	body := strings.Repeat("a", 2000)
	tests := []struct {
		name            string
		request, header http.Header
	}{
		{name: "range request", request: http.Header{"Range": {"bytes=0-10"}}},
		{
			name:    "request no-transform",
			request: http.Header{"Cache-Control": {"no-cache, No-Transform"}},
		},
		{
			name:   "response no-transform",
			header: http.Header{"Cache-Control": {"public", "no-transform"}},
		},
		{name: "already encoded", header: http.Header{"Content-Encoding": {"zstd"}}},
		{name: "content digest", header: http.Header{"Content-Digest": {"sha-256=:AA==:"}}},
		{name: "repr digest", header: http.Header{"Repr-Digest": {"sha-256=:AA==:"}}},
		{name: "legacy digest", header: http.Header{"Digest": {"sha-256=AA=="}}},
		{name: "content md5", header: http.Header{"Content-Md5": {"AA=="}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, "/", "br")
			maps.Copy(req.Header, tt.request)
			w := httptest.NewRecorder()
			newRouter(func(c *gin.Context) {
				maps.Copy(c.Writer.Header(), tt.header)
				c.String(http.StatusOK, body)
			}).ServeHTTP(w, req)
			assert.Equal(t, tt.header.Get("Content-Encoding"), w.Header().Get("Content-Encoding"))
			assert.Equal(t, body, w.Body.String())
			assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
		})
	}
}

func TestContentTypes(t *testing.T) {
	for contentType, want := range map[string]bool{
		"text/html; charset=utf-8":  true,
		"TEXT/PLAIN":                true,
		"application/json":          true,
		"application/problem+json":  true,
		"application/javascript":    true,
		"application/xml":           true,
		"application/atom+xml":      true,
		"application/wasm":          true,
		"image/svg+xml":             true,
		"text/event-stream":         false,
		"text/event-stream;x=y":     false,
		"image/png":                 false,
		"application/zip":           false,
		"application/octet-stream":  false,
		"application/grpc-web+json": true,
		"":                          false,
	} {
		assert.Equal(t, want, isCompressible(contentType), contentType)
	}
}

func TestSniffsUncompressedBody(t *testing.T) {
	png := "\x89PNG\x0D\x0A\x1A\x0A" + strings.Repeat("\x00", 2000)
	html := "<!DOCTYPE html>" + strings.Repeat("<p>", 1000)
	write := func(chunks ...string) gin.HandlerFunc {
		return func(c *gin.Context) {
			for _, chunk := range chunks {
				_, _ = c.Writer.WriteString(chunk)
			}
		}
	}
	t.Run("one write", func(t *testing.T) {
		w := serve(t, newRouter(write(html)), "br")
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		assertBody(t, w, "br", html)
	})
	t.Run("split writes", func(t *testing.T) {
		w := serve(t, newRouter(write(html[:5], html[5:])), "br")
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		assertBody(t, w, "br", html)
	})
	t.Run("incompressible", func(t *testing.T) {
		// net/http itself detects the type of uncompressed responses.
		resp := do(t, http.MethodGet, newServer(t, newRouter(write(png[:4], png[4:]))).URL, "br")
		assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
		assert.Empty(t, resp.Header.Get("Content-Encoding"))
		assert.Equal(t, png, resp.Body)
	})
	t.Run("short first write", func(t *testing.T) {
		for _, tt := range []struct{ body, contentType, encoding string }{
			{html, "text/html; charset=utf-8", "br"},
			{html[:100], "text/html; charset=utf-8", "br"}, // complete before sniffLen
			{png, "image/png", ""},
			{png[:100], "image/png", ""},
		} {
			for _, declared := range []bool{false, true} {
				srv := newServer(t, newRouter(func(c *gin.Context) {
					if declared {
						c.Header("Content-Length", strconv.Itoa(len(tt.body)))
					}
					write(tt.body[:4], tt.body[4:])(c)
				}, WithMinLength(1)))
				resp := do(t, http.MethodGet, srv.URL, "br")
				assert.Equal(t, tt.contentType, resp.Header.Get("Content-Type"))
				assert.Equal(t, tt.encoding, resp.Header.Get("Content-Encoding"))
				assert.Equal(t, tt.body, decodeString(t, tt.encoding, resp.Body))
			}
		}
	})
	t.Run("sniffing disabled", func(t *testing.T) {
		w := serve(t, newRouter(func(c *gin.Context) {
			c.Writer.Header()["Content-Type"] = nil
			write(html)(c)
		}), "br")
		assertBody(t, w, "", html)
	})
}

func TestVaryIsMerged(t *testing.T) {
	for _, tt := range []struct{ existing, want []string }{
		{[]string{"Origin"}, []string{"Origin, Accept-Encoding"}},
		{[]string{"Origin", "Cookie"}, []string{"Origin, Cookie, Accept-Encoding"}},
		{[]string{"Origin, accept-encoding"}, []string{"Origin, accept-encoding"}},
		{[]string{"*"}, []string{"*"}},
	} {
		for _, length := range []int{10, 2000} {
			w := serve(t, newRouter(func(c *gin.Context) {
				c.Writer.Header()["Vary"] = tt.existing
				c.String(http.StatusOK, strings.Repeat("a", length))
			}), "br")
			assert.Equal(t, tt.want, w.Header().Values("Vary"))
		}
	}
}

func TestCompressedHeaders(t *testing.T) {
	for etag, want := range map[string]string{`"abc"`: `W/"abc"`, `W/"abc"`: `W/"abc"`} {
		w := serve(t, newRouter(func(c *gin.Context) {
			c.Header("ETag", etag)
			c.Header("Accept-Ranges", "bytes")
			c.String(http.StatusOK, strings.Repeat("a", 2000))
		}), "br")
		assert.Equal(t, want, w.Header().Get("ETag"))
		assert.Empty(t, w.Header().Values("Accept-Ranges"))
	}
	w := serve(t, newRouter(func(c *gin.Context) {
		c.Header("ETag", `"abc"`)
		c.String(http.StatusOK, "small")
	}), "br")
	assert.Equal(t, `"abc"`, w.Header().Get("ETag"))
}

func TestNotModifiedWeakensETag(t *testing.T) {
	handlers := map[string]gin.HandlerFunc{
		"status only":    func(c *gin.Context) { c.Status(http.StatusNotModified) },
		"WriteHeaderNow": func(c *gin.Context) { c.AbortWithStatus(http.StatusNotModified) },
	}
	for name, handler := range handlers {
		for accept, want := range map[string]string{"br": `W/"abc"`, "": `"abc"`} {
			t.Run(name+" "+accept, func(t *testing.T) {
				w := serve(t, newRouter(func(c *gin.Context) {
					c.Header("ETag", `"abc"`)
					handler(c)
				}), accept)
				assert.Equal(t, http.StatusNotModified, w.Code)
				assert.Equal(t, want, w.Header().Get("ETag"))
				assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
			})
		}
	}
}

func TestNestedMiddleware(t *testing.T) {
	body := strings.Repeat("a", 2000)
	r := gin.New()
	r.Use(New())
	r.Group("/", New(WithMinLength(10))).GET("/", text(body))
	assertBody(t, serve(t, r, "br"), "br", body)
}

// TestConcurrentRequests checks that pooled encoders never mix up responses.
func TestConcurrentRequests(t *testing.T) {
	r := gin.New()
	r.Use(New())
	r.GET("/:id/:size", func(c *gin.Context) {
		var size int
		_, _ = fmt.Sscan(c.Param("size"), &size)
		c.String(http.StatusOK, payload(c.Param("id"), size))
	})
	srv := httptest.NewServer(r)
	defer srv.Close()

	check := func(id, encoding string, size int) error {
		req := newRequest(t, http.MethodGet, fmt.Sprintf("%s/%s/%d", srv.URL, id, size), encoding)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		got, err := decode(resp.Header.Get("Content-Encoding"), resp.Body)
		if err != nil {
			return err
		}
		if string(got) != payload(id, size) {
			return fmt.Errorf("response %s was corrupted", id)
		}
		want := encoding
		if encoding == "identity" || size < defaultMinLength {
			want = ""
		}
		if got := resp.Header.Get("Content-Encoding"); got != want {
			return fmt.Errorf("response %s: got encoding %q, want %q", id, got, want)
		}
		return nil
	}

	encodings := []string{"br", "gzip", "identity"}
	sizes := []int{100, 5000, 100000}
	var wg sync.WaitGroup
	for worker := range 12 {
		wg.Go(func() {
			for i := range 60 {
				id := fmt.Sprintf("%d-%d", worker, i)
				// Every worker goes through all nine combinations.
				err := check(id, encodings[(worker+i)%3], sizes[(worker+i/3)%3])
				assert.NoError(t, err)
			}
		})
	}
	wg.Wait()
}

func payload(id string, size int) string {
	return strings.Repeat("payload "+id+"\n", size/len("payload "+id+"\n")+1)
}

func BenchmarkMiddleware(b *testing.B) {
	record := `{"id":%d,"name":"user-%d","email":"user%d@example.com","active":true},`
	for _, size := range []int{1 << 10, 10 << 10, 100 << 10} {
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i := 0; buf.Len() < size; i++ {
			fmt.Fprintf(&buf, record, i, i*7919%10007, i)
		}
		body := buf.Bytes()[:size]
		handler := func(c *gin.Context) { c.Data(http.StatusOK, "application/json", body) }

		plain := gin.New()
		plain.GET("/", handler)
		for _, bm := range []struct {
			name, accept string
			handler      http.Handler
		}{
			{"none", "", plain},
			{"br", "br", newRouter(handler)},
			{"gzip", "gzip", newRouter(handler)},
		} {
			b.Run(fmt.Sprintf("size=%dKiB/enc=%s", size>>10, bm.name), func(b *testing.B) {
				req := newRequest(b, http.MethodGet, "/", bm.accept)
				b.ReportAllocs()
				var written int
				for b.Loop() {
					w := httptest.NewRecorder()
					bm.handler.ServeHTTP(w, req)
					written = w.Body.Len()
				}
				b.ReportMetric(float64(written), "body-bytes")
			})
		}
	}
}
