package httpclient

import (
	"io"
	"net/http"
	"net/http/httputil"
	"os"
	"slices"
	"strings"

	"golang.org/x/time/rate"
)

// textContentTypes are the content types dumped in full by verboseTransport,
// besides any text/* type.
func textContentTypes() []string {
	return []string{
		"application/geo+json",
		"application/geojson",
		"application/gpx+xml",
		"application/json",
		"application/ld+json",
		"application/vnd.google-earth.kml+xml",
		"application/x-www-form-urlencoded",
		"application/xml",
	}
}

func transport(t http.RoundTripper) http.RoundTripper {
	if t != nil {
		return t
	}
	return http.DefaultTransport
}

// rateLimitTransport waits on its limiter before each request.
type rateLimitTransport struct {
	limiter   *rate.Limiter
	transport http.RoundTripper
}

func (t *rateLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.limiter != nil {
		if err := t.limiter.Wait(req.Context()); err != nil {
			return nil, err
		}
	}
	return transport(t.transport).RoundTrip(req)
}

// verboseTransport writes each request and response to writer (stderr when
// nil), with the body only when its content type is text.
type verboseTransport struct {
	writer    io.Writer
	transport http.RoundTripper
}

func isText(header http.Header) bool {
	contentType := header.Get("Content-Type")
	if contentType == "" {
		return false
	}
	if strings.HasPrefix(contentType, "text/") {
		return true
	}
	mediaType, _, _ := strings.Cut(contentType, ";")
	return slices.Contains(textContentTypes(), strings.TrimSpace(mediaType))
}

func (t *verboseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	writer := t.writer
	if writer == nil {
		writer = os.Stderr
	}
	out, err := httputil.DumpRequestOut(req, isText(req.Header))
	if err != nil {
		return nil, err
	}
	if _, err = writer.Write(out); err != nil {
		return nil, err
	}
	res, err := transport(t.transport).RoundTrip(req)
	if err != nil {
		return nil, err
	}
	out, err = httputil.DumpResponse(res, isText(res.Header))
	if err != nil {
		return nil, err
	}
	if _, err = writer.Write(out); err != nil {
		return nil, err
	}
	return res, nil
}
