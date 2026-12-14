package httpclient

import (
	"io"
	"net/http"

	"golang.org/x/time/rate"
)

func NewRateLimitTransport(limiter *rate.Limiter) http.RoundTripper {
	return &rateLimitTransport{limiter: limiter}
}

func NewVerboseTransport(writer io.Writer) http.RoundTripper {
	return &verboseTransport{writer: writer}
}
