# brotli

[![Lint and Testing](https://github.com/gin-contrib/brotli/actions/workflows/testing.yml/badge.svg?branch=main)](https://github.com/gin-contrib/brotli/actions/workflows/testing.yml)
[![Trivy Security Scan](https://github.com/gin-contrib/brotli/actions/workflows/trivy-scan.yml/badge.svg?branch=main)](https://github.com/gin-contrib/brotli/actions/workflows/trivy-scan.yml)
[![codecov](https://codecov.io/gh/gin-contrib/brotli/branch/main/graph/badge.svg)](https://codecov.io/gh/gin-contrib/brotli)
[![Go Reference](https://pkg.go.dev/badge/github.com/gin-contrib/brotli.svg)](https://pkg.go.dev/github.com/gin-contrib/brotli)

Response compression middleware for [Gin](https://github.com/gin-gonic/gin). It negotiates the encoding from the `Accept-Encoding` request header: `br` is preferred, `gzip` is the fallback, and clients that accept neither get the response unchanged.

Brotli support comes from [andybalholm/brotli](https://github.com/andybalholm/brotli), a pure Go translation of [google/brotli](https://github.com/google/brotli), so cgo is not needed. It is slower than the C implementation, while compressed sizes are close to it.

## Usage

Download and install it:

```sh
go get github.com/gin-contrib/brotli
```

```go
package main

import (
  "log"
  "net/http"

  "github.com/gin-contrib/brotli"
  "github.com/gin-gonic/gin"
)

func main() {
  r := gin.Default()
  r.Use(brotli.New())

  r.GET("/", func(c *gin.Context) {
    c.JSON(http.StatusOK, gin.H{"message": "pong"})
  })

  if err := r.Run(":8080"); err != nil {
    log.Fatal(err)
  }
}
```

Register it after `gin.Recovery()`, so that a panic before any output still results in a clean 500 response. A runnable example is in [`_example`](_example/main.go).

## Options

| Option | Default | Description |
| --- | --- | --- |
| `WithBrotliLevel(int)` | `4` | Brotli level, 0 (fastest) to 11 (smallest) |
| `WithGzipLevel(int)` | `gzip.DefaultCompression` | Level of the gzip fallback, any level valid for `compress/gzip` |
| `WithMinLength(int)` | `1024` | Minimum uncompressed body length in bytes; `0` removes the threshold |
| `WithSkipper(func(*gin.Context) bool)` | none | Return `true` to leave a request alone |

Invalid levels and negative lengths panic when the option is created.

```go
r.Use(brotli.New(
  brotli.WithBrotliLevel(5),
  brotli.WithGzipLevel(gzip.BestSpeed),
  brotli.WithMinLength(2048),
  brotli.WithSkipper(func(c *gin.Context) bool {
    return c.Request.URL.Path == "/metrics"
  }),
))
```

Each `New()` has its own settings, so route groups can use different ones.

High brotli levels are very slow. Do not use level 11 for dynamic content.

## What is compressed

Text, JSON, JavaScript, XML, WASM, SVG, `+json` and `+xml` responses that reach the minimum length, including 4xx and 5xx responses. Never compressed are:

- responses with status 1xx, 204, 205, 206 or 304
- responses that already have a `Content-Encoding`
- responses with a `Content-Digest`, `Repr-Digest`, `Digest` or `Content-MD5` header, which compression would invalidate
- server-sent events (`text/event-stream`)
- requests with a `Range` header
- requests or responses with `Cache-Control: no-transform`
- upgrade requests such as WebSocket

Data below the minimum length is held back until the handler returns. If the handler sets no `Content-Type`, up to 512 bytes are also held back to detect it. Call `Flush` to send it immediately; the minimum length is then ignored.

## Vary and skippers

`Accept-Encoding` is added to `Vary` on every response the middleware handles, compressed or not, and existing values are kept. Skipped requests and upgrades are left alone entirely. If your skipper decides based on a request header, such as `Accept-Encoding`, you must set `Vary` yourself or caches may serve the wrong variant.

## Security: BREACH

Compression can leak secrets over HTTPS. If one compressed response contains both a secret (such as a CSRF token) and content an attacker controls (such as a reflected query parameter), the attacker can recover the secret from response sizes. See [breachattack.com](https://www.breachattack.com/). Use `WithSkipper` to exclude such responses.

## Benchmarks

Median of 10 runs on an Apple M3 (macOS, Go 1.27.3) with the default levels: brotli 4 and `gzip.DefaultCompression`. The payload is generated JSON.

| Payload | Encoding | Time/op | Body size | Memory/op | Allocs/op |
| --- | --- | --- | --- | --- | --- |
| 1 KiB | no middleware | 0.507 µs ± 3% | 1,024 B | 2.00 KiB | 12 |
| 1 KiB | br | 18.95 µs ± 1% | 169 B (-83.5%) | 1.45 KiB | 16 |
| 1 KiB | gzip | 7.03 µs ± 1% | 217 B (-78.8%) | 1.71 KiB | 17 |
| 10 KiB | no middleware | 1.24 µs ± 2% | 10,240 B | 11.01 KiB | 12 |
| 10 KiB | br | 65.11 µs ± 1% | 980 B (-90.4%) | 2.30 KiB | 16 |
| 10 KiB | gzip | 27.11 µs ± 0% | 1,254 B (-87.8%) | 5.27 KiB | 20 |
| 100 KiB | no middleware | 8.65 µs ± 6% | 102,400 B | 105.06 KiB | 12 |
| 100 KiB | br | 530.6 µs ± 5% | 9,436 B (-90.8%) | 14.89 KiB | 16 |
| 100 KiB | gzip | 239.4 µs ± 4% | 11,560 B (-88.7%) | 33.58 KiB | 23 |

For this payload, brotli bodies are 18–22% smaller than gzip and take 2.2–2.7 times as long to produce. The JSON is repetitive, so real responses usually compress less. Responses are recorded in memory: network time is not included, and memory includes the recorded body, which is why it is lower with compression.

Reproduce the results with [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat):

```sh
go install golang.org/x/perf/cmd/benchstat@latest
go test -run '^$' -bench . -benchmem -count=10 . > bench.txt
benchstat -row /size -col /enc bench.txt
```

<details>
<summary>Benchmark code</summary>

From [`brotli_test.go`](brotli_test.go), which also contains the `newRouter` and `newRequest` helpers:

```go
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
```

</details>

## Do not combine with gin-contrib/gzip

This middleware already falls back to gzip. When both are used on the same route, `gin-contrib/gzip` sets `Content-Encoding` first and clients usually only get gzip. Use one or the other.
