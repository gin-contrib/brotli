package brotli

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	andybrotli "github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newGinWriter(w http.ResponseWriter) gin.ResponseWriter {
	c, _ := gin.CreateTestContext(w)
	return c.Writer
}

func newServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// response is a fully read HTTP response with the raw, undecoded body.
type response struct {
	StatusCode int
	Header     http.Header
	Body       string
}

// do sends a request over real HTTP.
func do(t *testing.T, method, target, accept string) response {
	t.Helper()
	if accept == "" {
		accept = "identity" // keeps the transport from adding gzip
	}
	resp, err := http.DefaultClient.Do(newRequest(t, method, target, accept))
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{resp.StatusCode, resp.Header, string(body)}
}

func decodeString(t *testing.T, encoding, body string) string {
	t.Helper()
	got, err := decode(encoding, strings.NewReader(body))
	require.NoError(t, err)
	return string(got)
}

func TestDefaultNotFoundAndMethodNotAllowed(t *testing.T) {
	r := newRouter(text("ok"))
	r.HandleMethodNotAllowed = true
	srv := newServer(t, r)

	resp := do(t, http.MethodGet, srv.URL+"/missing", "br")
	body := resp.Body
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, "404 page not found", body)
	assert.Empty(t, resp.Header.Get("Content-Encoding"))
	assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))

	resp = do(t, http.MethodPost, srv.URL+"/", "br")
	body = resp.Body
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Equal(t, "405 method not allowed", body)
}

func TestCustomNotFoundIsCompressed(t *testing.T) {
	body := strings.Repeat("missing ", 500)
	r := newRouter(text("ok"))
	r.NoRoute(func(c *gin.Context) { c.String(http.StatusNotFound, body) })
	resp := do(t, http.MethodGet, newServer(t, r).URL+"/missing", "br")
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, "br", resp.Header.Get("Content-Encoding"))
	assert.Equal(t, body, decodeString(t, "br", resp.Body))
}

func TestPanic(t *testing.T) {
	newPanicServer := func(t *testing.T, before gin.HandlerFunc) *httptest.Server {
		r := gin.New()
		r.Use(gin.RecoveryWithWriter(io.Discard))
		r.Use(func(c *gin.Context) {
			original := c.Writer
			defer func() { assert.Same(t, original, c.Writer, "c.Writer must be restored") }()
			c.Next()
		})
		r.Use(New())
		r.GET("/", func(c *gin.Context) {
			before(c)
			panic("boom")
		})
		return newServer(t, r)
	}

	t.Run("before output", func(t *testing.T) {
		srv := newPanicServer(t, text("partial"))
		resp := do(t, http.MethodGet, srv.URL, "br")
		body := resp.Body
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Empty(t, body)
		assert.Empty(t, resp.Header.Get("Content-Encoding"))
		assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))
	})
	t.Run("before output with Content-Length", func(t *testing.T) {
		// Without a Content-Type, a short write is held back for sniffing.
		srv := newPanicServer(t, func(c *gin.Context) {
			c.Header("Content-Length", "5000")
			_, _ = c.Writer.WriteString("partial")
		})
		resp := do(t, http.MethodGet, srv.URL, "br")
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Empty(t, resp.Body)
		assert.Equal(t, "0", resp.Header.Get("Content-Length"))
	})
	t.Run("after output", func(t *testing.T) {
		srv := newPanicServer(t, func(c *gin.Context) {
			c.String(http.StatusOK, "partial")
			c.Writer.Flush()
		})
		resp := do(t, http.MethodGet, srv.URL, "br")
		body := resp.Body
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "br", resp.Header.Get("Content-Encoding"))
		got, err := decode("br", strings.NewReader(body))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, "partial", string(got))
	})
}

func TestStreaming(t *testing.T) {
	proceed := make(chan struct{})
	srv := newServer(t, newRouter(func(c *gin.Context) {
		c.Header("Content-Type", "text/plain")
		_, _ = c.Writer.WriteString("first")
		c.Writer.Flush()
		<-proceed
		_, _ = c.Writer.WriteString("second")
	}))
	resp, err := http.DefaultClient.Do(newRequest(t, http.MethodGet, srv.URL, "br"))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "br", resp.Header.Get("Content-Encoding"))

	body := andybrotli.NewReader(resp.Body)
	first := make([]byte, len("first"))
	_, err = io.ReadFull(body, first)
	close(proceed) // only released after the first chunk has arrived
	require.NoError(t, err)
	assert.Equal(t, "first", string(first))
	rest, err := io.ReadAll(body)
	require.NoError(t, err)
	assert.Equal(t, "second", string(rest))
}

func TestServerSentEvents(t *testing.T) {
	srv := newServer(t, newRouter(func(c *gin.Context) {
		c.SSEvent("message", strings.Repeat("a", 2000))
		c.Writer.Flush()
	}))
	resp := do(t, http.MethodGet, srv.URL, "br")
	body := resp.Body
	assert.Empty(t, resp.Header.Get("Content-Encoding"))
	assert.Equal(t, "event:message\ndata:"+strings.Repeat("a", 2000)+"\n\n", body)
}

func TestFlushBeforeWrite(t *testing.T) {
	for contentType, encoding := range map[string]string{"text/plain": "br", "image/png": "", "": ""} {
		srv := newServer(t, newRouter(func(c *gin.Context) {
			if contentType != "" {
				c.Header("Content-Type", contentType)
			}
			c.Writer.Flush()
			_, _ = c.Writer.WriteString("data")
		}))
		resp := do(t, http.MethodGet, srv.URL, "br")
		body := resp.Body
		assert.Equal(t, encoding, resp.Header.Get("Content-Encoding"), contentType)
		assert.Equal(t, "data", decodeString(t, encoding, body))
	}
}

func TestFlushWithDeclaredEmptyBody(t *testing.T) {
	w := serve(t, newRouter(func(c *gin.Context) {
		c.Header("Content-Type", "text/plain")
		c.Header("Content-Length", "0")
		c.Writer.Flush()
	}), "br")
	assertBody(t, w, "", "")
}

func TestHead(t *testing.T) {
	const length = "5000"
	declare := func(contentType, length string) gin.HandlerFunc {
		return func(c *gin.Context) {
			if contentType != "" {
				c.Header("Content-Type", contentType)
			}
			c.Header("ETag", `"abc"`)
			c.Header("Content-Length", length)
			if c.Request.Method == http.MethodGet {
				_, _ = c.Writer.WriteString(strings.Repeat("a", 5000))
			}
		}
	}

	t.Run("matches GET", func(t *testing.T) {
		srv := newServer(t, newRouter(declare("text/plain", length)))
		get := do(t, http.MethodGet, srv.URL, "br")
		head := do(t, http.MethodHead, srv.URL, "br")
		assert.Empty(t, head.Body)
		for _, name := range []string{"Content-Encoding", "ETag", "Vary", "Content-Type", "Accept-Ranges"} {
			assert.Equal(t, get.Header.Get(name), head.Header.Get(name), name)
		}
		assert.Equal(t, "br", head.Header.Get("Content-Encoding"))
		assert.NotEqual(t, length, head.Header.Get("Content-Length"))
	})
	t.Run("below threshold", func(t *testing.T) {
		srv := newServer(t, newRouter(declare("text/plain", "10")))
		head := do(t, http.MethodHead, srv.URL, "br")
		assert.Empty(t, head.Header.Get("Content-Encoding"))
		assert.Equal(t, "10", head.Header.Get("Content-Length"))
	})
	t.Run("incompressible", func(t *testing.T) {
		srv := newServer(t, newRouter(declare("image/png", length)))
		head := do(t, http.MethodHead, srv.URL, "br")
		assert.Empty(t, head.Header.Get("Content-Encoding"))
		assert.Equal(t, length, head.Header.Get("Content-Length"))
	})
	t.Run("unknown type", func(t *testing.T) {
		srv := newServer(t, newRouter(declare("", length)))
		head := do(t, http.MethodHead, srv.URL, "br")
		assert.Empty(t, head.Header.Get("Content-Encoding"))
		assert.Empty(t, head.Header.Get("Content-Length"))
	})
	t.Run("handler writes a body", func(t *testing.T) {
		srv := newServer(t, newRouter(text(strings.Repeat("a", 5000))))
		head := do(t, http.MethodHead, srv.URL, "br")
		assert.Empty(t, head.Body)
		assert.Equal(t, "br", head.Header.Get("Content-Encoding"))
		assert.NotEqual(t, length, head.Header.Get("Content-Length"))
	})
}

func TestStaticFile(t *testing.T) {
	content := strings.Repeat("body { color: red }\n", 500)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.css"), []byte(content), 0o600))
	r := gin.New()
	r.Use(New())
	r.Static("/static", dir)
	target := newServer(t, r).URL + "/static/a.css"

	resp := do(t, http.MethodGet, target, "br")
	body := resp.Body
	assert.Equal(t, "br", resp.Header.Get("Content-Encoding"))
	assert.Equal(t, content, decodeString(t, "br", body))
	assert.Empty(t, resp.Header.Get("Accept-Ranges"))

	head := do(t, http.MethodHead, target, "br")
	assert.Equal(t, "br", head.Header.Get("Content-Encoding"))
	assert.Empty(t, head.Header.Get("Content-Length"))

	req := newRequest(t, http.MethodGet, target, "br")
	req.Header.Set("Range", "bytes=0-3")
	partial, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer partial.Body.Close()
	got, err := io.ReadAll(partial.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusPartialContent, partial.StatusCode)
	assert.Equal(t, "body", string(got))

	req = newRequest(t, http.MethodGet, target, "br")
	req.Header.Set("If-Modified-Since", resp.Header.Get("Last-Modified"))
	cached, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer cached.Body.Close()
	assert.Equal(t, http.StatusNotModified, cached.StatusCode)
	assert.Empty(t, cached.Header.Get("Content-Encoding"))
}

func TestReverseProxy(t *testing.T) {
	content := strings.Repeat("upstream ", 1000)
	for name, upstream := range map[string]http.Handler{
		"plain upstream": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, content)
		}),
		"compressed upstream": newRouter(text(content)),
	} {
		t.Run(name, func(t *testing.T) {
			target, err := url.Parse(newServer(t, upstream).URL)
			require.NoError(t, err)
			proxy := &httputil.ReverseProxy{
				Rewrite:       func(r *httputil.ProxyRequest) { r.SetURL(target) },
				FlushInterval: -1,
			}
			srv := newServer(t, newRouter(gin.WrapH(proxy)))
			resp := do(t, http.MethodGet, srv.URL, "br")
			body := resp.Body
			assert.Equal(t, []string{"br"}, resp.Header.Values("Content-Encoding"))
			assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))
			assert.Equal(t, content, decodeString(t, "br", body))
		})
	}
}

func TestBufferedDataCountsAsWritten(t *testing.T) {
	w := serve(t, newRouter(func(c *gin.Context) {
		assert.False(t, c.Writer.Written())
		assert.Equal(t, -1, c.Writer.Size())
		c.String(http.StatusCreated, "12345")
		assert.True(t, c.Writer.Written())
		assert.Equal(t, 5, c.Writer.Size())
		c.Writer.WriteHeader(http.StatusTeapot)
		assert.Equal(t, http.StatusCreated, c.Writer.Status())
	}), "br")
	assert.Equal(t, http.StatusCreated, w.Code)
	assertBody(t, w, "", "12345")
}

func TestEmptyWriteCountsAsWritten(t *testing.T) {
	w := serve(t, newRouter(func(c *gin.Context) {
		_, _ = c.Writer.Write(nil)
		assert.True(t, c.Writer.Written())
		c.Writer.WriteHeader(http.StatusTeapot)
	}), "br")
	assert.Equal(t, http.StatusOK, w.Code)
	assertBody(t, w, "", "")
}

func TestWriteHeaderNow(t *testing.T) {
	body := strings.Repeat("a", 2000)
	t.Run("empty buffer", func(t *testing.T) {
		rec := httptest.NewRecorder()
		newRouter(func(c *gin.Context) {
			c.Status(http.StatusAccepted)
			c.Writer.WriteHeaderNow()
			assert.Equal(t, http.StatusAccepted, rec.Code)
			assert.Zero(t, rec.Body.Len())
			c.Writer.WriteHeaderNow()
			_, _ = c.Writer.WriteString(body)
		}).ServeHTTP(rec, newRequest(t, http.MethodGet, "/", "br"))
		assertBody(t, rec, "", body)
		assert.Equal(t, "Accept-Encoding", rec.Header().Get("Vary"))
	})
	t.Run("buffered data", func(t *testing.T) {
		rec := httptest.NewRecorder()
		newRouter(func(c *gin.Context) {
			c.String(http.StatusOK, "start ")
			assert.Zero(t, rec.Body.Len())
			c.Writer.WriteHeaderNow()
			assert.Equal(t, "start ", rec.Body.String())
			_, _ = c.Writer.WriteString(body)
		}).ServeHTTP(rec, newRequest(t, http.MethodGet, "/", "br"))
		assertBody(t, rec, "", "start "+body)
	})
}

func TestHijack(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		srv := newServer(t, newRouter(func(c *gin.Context) {
			conn, _, err := c.Writer.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, "raw")
			_, err = c.Writer.WriteString("late")
			assert.ErrorIs(t, err, http.ErrHijacked)
		}))
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		require.NoError(t, err)
		defer conn.Close()
		require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
		_, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nAccept-Encoding: br\r\n\r\n")
		require.NoError(t, err)
		got, err := io.ReadAll(bufio.NewReader(conn))
		require.NoError(t, err)
		assert.Equal(t, "raw", string(got))
	})
	for name, before := range map[string]gin.HandlerFunc{
		"buffered":   text("data"),
		"compressed": text(strings.Repeat("a", 2000)),
		"plain": func(c *gin.Context) {
			c.Data(http.StatusOK, "image/png", []byte("data"))
		},
	} {
		t.Run("rejected when "+name, func(t *testing.T) {
			srv := newServer(t, newRouter(func(c *gin.Context) {
				before(c)
				_, _, err := c.Writer.Hijack()
				assert.Error(t, err)
			}))
			resp := do(t, http.MethodGet, srv.URL, "br")
			body := resp.Body
			assert.NotEmpty(t, decodeString(t, resp.Header.Get("Content-Encoding"), body))
		})
	}
}

func TestResponseController(t *testing.T) {
	srv := newServer(t, newRouter(func(c *gin.Context) {
		rc := http.NewResponseController(c.Writer)
		if err := rc.SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Errorf("set write deadline: %v", err)
		}
		c.String(http.StatusOK, "ok")
	}))
	assert.Equal(t, "ok", do(t, http.MethodGet, srv.URL, "br").Body)
}

var errBroken = errors.New("broken pipe")

type brokenWriter struct{ *httptest.ResponseRecorder }

func (brokenWriter) Write([]byte) (int, error)       { return 0, errBroken }
func (brokenWriter) WriteString(string) (int, error) { return 0, errBroken }

// TestWriteErrors also checks that only healthy encoders return to the pool.
func TestWriteErrors(t *testing.T) {
	for _, encoding := range []string{"br", "gzip"} {
		newWriter := func(target http.ResponseWriter) (*responseWriter, *recordingEncoder) {
			enc := &recordingEncoder{target: target}
			pool := &sync.Pool{New: func() any { return enc }}
			w := &responseWriter{
				ResponseWriter: newGinWriter(target),
				request:        newRequest(t, http.MethodGet, "/", encoding),
				encoding:       encoding,
				pool:           pool,
				minLength:      10,
			}
			w.Header().Set("Content-Type", "text/plain")
			return w, enc
		}

		w, enc := newWriter(httptest.NewRecorder())
		_, err := w.WriteString("0123456789")
		require.NoError(t, err)
		w.finish()
		assert.Equal(t, io.Discard, enc.target, "a healthy encoder is reset for reuse")

		w, enc = newWriter(brokenWriter{httptest.NewRecorder()})
		_, err = w.WriteString("0123456789")
		require.ErrorIs(t, err, errBroken)
		w.finish()
		assert.NotEqual(t, io.Discard, enc.target, "a failed encoder is dropped")
		assert.False(t, enc.closed)

		// Buffered data that cannot be sent is reported by the Write that sends it.
		w, _ = newWriter(brokenWriter{httptest.NewRecorder()})
		_, err = w.WriteString("01234")
		require.NoError(t, err)
		_, err = w.WriteString("56789")
		require.ErrorIs(t, err, errBroken)

		// A failing Flush also disqualifies the encoder.
		w, enc = newWriter(brokenWriter{httptest.NewRecorder()})
		_, _ = w.WriteString("01234")
		w.Flush()
		w.finish()
		assert.NotEqual(t, io.Discard, enc.target)

		// After a panic the stream is left unfinished.
		w, enc = newWriter(httptest.NewRecorder())
		_, _ = w.WriteString("0123456789")
		w.abort()
		assert.False(t, enc.closed)
		assert.NotEqual(t, io.Discard, enc.target)
	}
}

// recordingEncoder is an identity encoder that records its lifecycle.
type recordingEncoder struct {
	target io.Writer
	closed bool
}

func (e *recordingEncoder) Write(p []byte) (int, error) { return e.target.Write(p) }
func (e *recordingEncoder) Close() error                { e.closed = true; return nil }
func (e *recordingEncoder) Reset(w io.Writer)           { e.target = w }
func (e *recordingEncoder) Flush() error                { return nil }

func TestClientDisconnect(t *testing.T) {
	r := newRouter(func(c *gin.Context) {
		c.Header("Content-Type", "text/plain")
		for range 3 {
			_, _ = c.Writer.WriteString(strings.Repeat("a", 2000))
			c.Writer.Flush()
		}
		_, err := c.Writer.WriteString("more")
		assert.ErrorIs(t, err, errBroken)
	})
	for _, encoding := range []string{"br", "gzip"} {
		assert.NotPanics(t, func() {
			r.ServeHTTP(
				brokenWriter{httptest.NewRecorder()},
				newRequest(t, http.MethodGet, "/", encoding),
			)
		})
	}
}
