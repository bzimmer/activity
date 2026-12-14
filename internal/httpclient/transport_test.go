package httpclient_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"golang.org/x/time/rate"

	"github.com/bzimmer/activity/internal/httpclient"
)

const quote = "The mountains are calling & I must go"

func transportServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/text", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(quote))
	})
	mux.HandleFunc("/json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"quote":"` + quote + `"}`))
	})
	mux.HandleFunc("/binary", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte(quote))
	})
	mux.HandleFunc("/empty", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	svr := httptest.NewServer(mux)
	t.Cleanup(svr.Close)
	return svr
}

func TestRateLimitTransport(t *testing.T) {
	t.Parallel()
	a := assert.New(t)
	svr := transportServer(t)

	client := http.Client{Transport: httpclient.NewRateLimitTransport(rate.NewLimiter(rate.Every(time.Minute), 1))}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, svr.URL+"/json", nil)
	a.NoError(err)
	res, err := client.Do(req)
	a.NoError(err)
	a.NoError(res.Body.Close())

	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, svr.URL+"/json", nil)
	a.NoError(err)
	res, err = client.Do(req)
	a.Error(err)
	a.Nil(res)
}

func TestVerboseTransport(t *testing.T) {
	t.Parallel()
	svr := transportServer(t)

	for _, tt := range []struct {
		path, want, absent string
	}{
		{path: "/text", want: quote},
		{path: "/json", want: quote},
		{path: "/binary", want: "image/jpeg", absent: quote},
		{path: "/empty", want: "204 No Content"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			a := assert.New(t)
			var buf bytes.Buffer
			client := http.Client{Transport: httpclient.NewVerboseTransport(&buf)}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, svr.URL+tt.path, nil)
			a.NoError(err)
			res, err := client.Do(req)
			a.NoError(err)
			a.NoError(res.Body.Close())
			a.Contains(buf.String(), "GET "+tt.path)
			a.Contains(buf.String(), tt.want)
			if tt.absent != "" {
				a.NotContains(buf.String(), tt.absent)
			}
		})
	}
}
