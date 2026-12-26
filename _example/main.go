package main

import (
	"log"
	"net/http"

	"github.com/gin-contrib/brotli"

	"github.com/gin-gonic/gin"
)

type item struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func main() {
	r := gin.Default()

	r.Use(brotli.New())

	// More than 1 KiB of JSON: compressed.
	r.GET("/large", func(c *gin.Context) {
		items := make([]item, 100)
		for i := range items {
			items[i] = item{
				ID:          i,
				Name:        "gin",
				Description: "Gin is a web framework written in Go.",
			}
		}
		c.JSON(http.StatusOK, items)
	})

	// Below the default minimum length: sent as is.
	r.GET("/small", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "pong"})
	})

	// Listen and Server in 0.0.0.0:8080
	if err := r.Run(":8080"); err != nil {
		log.Fatal(err)
	}
}
