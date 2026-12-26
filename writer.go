package brotli

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// sniffLen is the number of bytes http.DetectContentType considers.
const sniffLen = 512

var errHijackAlreadyWritten = errors.New("brotli: response body already written")

type state int

const (
	statePending    state = iota // not decided yet, writes go to the buffer
	statePlain                   // passing writes through unchanged
	stateCompressed              // passing writes through the encoder
	stateHijacked                // the connection belongs to the caller
)

// responseWriter delays the decision to compress until output is needed.
type responseWriter struct {
	gin.ResponseWriter
	request   *http.Request
	encoding  string // negotiated encoding, empty if none
	pool      *sync.Pool
	minLength int

	state  state
	buffer bytes.Buffer
	// wrote is set by the first Write, even an empty one: from then on the
	// handler must see the response as started.
	wrote bool

	encoder encoder
	failed  bool // the encoder returned an error and must not be reused
}

var _ gin.ResponseWriter = (*responseWriter)(nil)

// Unwrap supports http.ResponseController.
func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if w.state != statePending {
		return w.send(data)
	}

	w.wrote = true
	if len(data) == 0 {
		return 0, nil
	}

	compress := w.allowed()
	contentType, typed := w.contentType()
	if typed && !isCompressible(contentType) {
		compress = false
	}
	if compress {
		buffered := w.buffer.Len() + len(data)
		length, declared := w.declaredLength()
		if !declared {
			length = buffered
		}
		// Below the threshold more data may still reach it. Without a content
		// type, a short first write is not enough to detect it reliably.
		if (!declared && length < w.minLength) ||
			(length >= w.minLength && !typed && buffered < sniffLen) {
			return w.buffer.Write(data)
		}
		compress = length >= w.minLength && w.resolveContentType(data)
	}

	if err := w.commit(compress); err != nil {
		return 0, err
	}
	return w.send(data)
}

func (w *responseWriter) WriteString(s string) (int, error) {
	if w.state == statePlain {
		return w.ResponseWriter.WriteString(s)
	}
	return w.Write([]byte(s))
}

// WriteHeader ignores status changes once data has been buffered, as Gin does
// once data has been sent.
func (w *responseWriter) WriteHeader(code int) {
	if w.pendingData() {
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

// WriteHeaderNow sends the headers. If nothing has been decided yet, the
// response is sent uncompressed.
func (w *responseWriter) WriteHeaderNow() {
	if w.state == statePending {
		w.startPlain()
		w.ResponseWriter.WriteHeaderNow()
		_ = w.drain()
		return
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *responseWriter) Written() bool {
	return w.pendingData() || w.ResponseWriter.Written()
}

func (w *responseWriter) Size() int {
	if w.pendingData() {
		return w.buffer.Len()
	}
	return w.ResponseWriter.Size()
}

// Flush sends everything written so far, deciding regardless of the minimum
// length if necessary.
func (w *responseWriter) Flush() {
	if w.state == statePending {
		length, declared := w.declaredLength()
		empty := declared && length == 0
		_ = w.commit(!empty && w.allowed() && w.resolveContentType(nil))
	}
	if w.state == stateCompressed {
		if err := w.encoder.Flush(); err != nil {
			w.failed = true
		}
	}
	w.ResponseWriter.Flush()
}

func (w *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.state == stateCompressed || w.buffer.Len() > 0 {
		return nil, nil, errHijackAlreadyWritten
	}
	conn, rw, err := w.ResponseWriter.Hijack()
	if err == nil {
		w.state = stateHijacked
	}
	return conn, rw, err
}

// finish completes the response after the handlers returned normally. There is
// nobody left to report write errors to.
func (w *responseWriter) finish() {
	if w.state == statePending {
		w.finishPending()
	}
	if w.state != stateCompressed || w.failed || w.encoder.Close() != nil {
		return
	}
	w.encoder.Reset(io.Discard) // do not retain the response in the pool
	w.pool.Put(w.encoder)
}

func (w *responseWriter) finishPending() {
	if w.buffer.Len() > 0 {
		// The data is below the threshold or was held back for sniffing.
		length, declared := w.declaredLength()
		if !declared {
			length = w.buffer.Len()
		}
		_ = w.commit(length >= w.minLength && w.allowed() && w.resolveContentType(nil))
		return
	}
	if w.request.Method == http.MethodHead {
		w.matchGetHeaders()
	}
	w.startPlain()
	if w.wrote {
		_, _ = w.ResponseWriter.Write(nil)
	}
}

// matchGetHeaders handles HEAD responses that only declare a Content-Length:
// they need the headers the compressed GET response would have.
func (w *responseWriter) matchGetHeaders() {
	length, declared := w.declaredLength()
	if !declared || length == 0 || length < w.minLength || !w.allowed() {
		return
	}
	contentType, ok := w.contentType()
	switch {
	case !ok:
		// GET would sniff the body, so whether it is compressed is unknown.
		w.Header().Del("Content-Length")
	case isCompressible(contentType):
		w.setCompressedHeaders()
	}
}

// abort cleans up after a panic. Unsent data is dropped so that a recovery
// middleware can still produce its own response. A started stream is left
// without its trailer, so that the client can tell it is incomplete, and its
// encoder is not reused.
func (w *responseWriter) abort() {
	if w.state != statePending {
		return
	}
	addVary(w.Header())
	if w.wrote {
		// It described the dropped data, not the response that replaces it.
		w.Header().Del("Content-Length")
	}
}

// pendingData reports whether the handler has written data that has not been
// passed on yet.
func (w *responseWriter) pendingData() bool {
	return w.state == statePending && w.wrote
}

// commit settles whether to compress and sends the buffered data.
func (w *responseWriter) commit(compress bool) error {
	if compress {
		w.startCompressed()
	} else {
		w.startPlain()
	}
	return w.drain()
}

func (w *responseWriter) startPlain() {
	w.state = statePlain
	addVary(w.Header())
	if w.Status() == http.StatusNotModified && w.encoding != "" {
		weakenETag(w.Header())
	}
}

func (w *responseWriter) startCompressed() {
	w.state = stateCompressed
	addVary(w.Header())
	w.setCompressedHeaders()
	w.encoder = w.pool.Get().(encoder)
	w.encoder.Reset(w.ResponseWriter)
	// The encoder may hold data back; the status must be final regardless.
	w.ResponseWriter.WriteHeaderNow()
}

func (w *responseWriter) setCompressedHeaders() {
	header := w.Header()
	header.Set("Content-Encoding", w.encoding)
	header.Del("Content-Length")
	header.Del("Accept-Ranges")
	weakenETag(header)
}

func (w *responseWriter) drain() error {
	if w.buffer.Len() == 0 {
		return nil
	}
	_, err := w.send(w.buffer.Bytes())
	w.buffer = bytes.Buffer{}
	return err
}

func (w *responseWriter) send(data []byte) (int, error) {
	if w.state != stateCompressed {
		return w.ResponseWriter.Write(data)
	}
	n, err := w.encoder.Write(data)
	if err != nil {
		w.failed = true
	}
	return n, err
}

// allowed reports whether everything but the content type and the length
// permits compression.
func (w *responseWriter) allowed() bool {
	if w.encoding == "" || w.ResponseWriter.Written() {
		return false
	}
	switch status := w.Status(); {
	case status < http.StatusOK,
		status == http.StatusNoContent,
		status == http.StatusResetContent,
		status == http.StatusPartialContent,
		status == http.StatusNotModified:
		return false
	}
	// Digests cover the encoded body, so compressing would invalidate them.
	for _, name := range []string{"Content-Digest", "Repr-Digest", "Digest", "Content-MD5"} {
		if w.Header().Get(name) != "" {
			return false
		}
	}
	return w.request.Header.Get("Range") == "" &&
		w.Header().Get("Content-Encoding") == "" &&
		!hasToken(w.request.Header.Values("Cache-Control"), "no-transform") &&
		!hasToken(w.Header().Values("Cache-Control"), "no-transform")
}

func (w *responseWriter) declaredLength() (int, bool) {
	length, err := strconv.Atoi(w.Header().Get("Content-Length"))
	return length, err == nil && length >= 0
}

// contentType returns the Content-Type set by the handler. As in net/http, a
// key without a value counts as set and disables sniffing.
func (w *responseWriter) contentType() (string, bool) {
	_, ok := w.Header()["Content-Type"]
	return w.Header().Get("Content-Type"), ok
}

// resolveContentType reports whether the content type is compressible. If the
// handler did not set one, it is detected from the buffer followed by data and
// stored, because net/http does not sniff once Content-Encoding is set.
func (w *responseWriter) resolveContentType(data []byte) bool {
	if contentType, ok := w.contentType(); ok {
		return isCompressible(contentType)
	}
	sample := data
	if w.buffer.Len() > 0 {
		sample = bytes.Clone(w.buffer.Bytes()[:min(w.buffer.Len(), sniffLen)])
		sample = append(sample, data[:min(len(data), sniffLen-len(sample))]...)
	}
	if len(sample) == 0 {
		return false
	}
	contentType := http.DetectContentType(sample)
	if !isCompressible(contentType) {
		return false
	}
	w.Header().Set("Content-Type", contentType)
	return true
}

func isCompressible(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch mediaType {
	case "text/event-stream":
		return false
	case "application/json",
		"application/javascript",
		"application/x-javascript",
		"application/xml",
		"application/wasm":
		return true
	}
	return strings.HasPrefix(mediaType, "text/") ||
		strings.HasSuffix(mediaType, "+json") ||
		strings.HasSuffix(mediaType, "+xml") // includes image/svg+xml
}

func addVary(header http.Header) {
	values := header.Values("Vary")
	if hasToken(values, "Accept-Encoding") || hasToken(values, "*") {
		return
	}
	merged := "Accept-Encoding"
	if existing := strings.Join(values, ", "); existing != "" {
		merged = existing + ", " + merged
	}
	header.Set("Vary", merged)
}

func weakenETag(header http.Header) {
	if etag := header.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		header.Set("ETag", "W/"+etag)
	}
}
