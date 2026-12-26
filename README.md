# brotli

[![Lint and Testing](https://github.com/gin-contrib/brotli/actions/workflows/testing.yml/badge.svg?branch=main)](https://github.com/gin-contrib/brotli/actions/workflows/testing.yml)
[![Trivy Security Scan](https://github.com/gin-contrib/brotli/actions/workflows/trivy-scan.yml/badge.svg?branch=main)](https://github.com/gin-contrib/brotli/actions/workflows/trivy-scan.yml)
[![codecov](https://codecov.io/gh/gin-contrib/brotli/branch/main/graph/badge.svg)](https://codecov.io/gh/gin-contrib/brotli)
[![Go Reference](https://pkg.go.dev/badge/github.com/gin-contrib/brotli.svg)](https://pkg.go.dev/github.com/gin-contrib/brotli)

Response compression middleware for [Gin](https://github.com/gin-gonic/gin). It negotiates the encoding from the `Accept-Encoding` request header: `br` is preferred, `gzip` is the fallback, and clients that accept neither get the response unchanged.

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

## Do not combine with gin-contrib/gzip

This middleware already falls back to gzip. When both are used on the same route, `gin-contrib/gzip` sets `Content-Encoding` first and clients usually only get gzip. Use one or the other.
