package httpclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"golang.org/x/time/rate"

	"github.com/bzimmer/activity/internal/httpclient"
)

// testFaultError is a minimal Fault implementation used only in tests.
type testFaultError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (f *testFaultError) Error() string { return f.Message }

func (f *testFaultError) HTTPStatusCode() int { return f.Code }

func (f *testFaultError) SetDefaults(code int, message string) {
	if f.Code == 0 {
		f.Code = code
	}
	if f.Message == "" {
		f.Message = message
	}
}

func newClient(before func(*http.ServeMux)) (*httpclient.Client[*testFaultError], *httptest.Server) {
	mux := http.NewServeMux()
	if before != nil {
		before(mux)
	}
	svr := httptest.NewServer(mux)
	c := httpclient.New(func() *testFaultError { return &testFaultError{} })
	return c, svr
}

func TestNew(t *testing.T) {
	t.Parallel()
	a := assert.New(t)
	c := httpclient.New(func() *testFaultError { return &testFaultError{} })
	a.NotNil(c)
	a.NotNil(c.HTTP)
	a.NotNil(c.Token)
}

func TestDo(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	type result struct {
		Foo string `json:"foo"`
	}

	tests := []struct {
		name   string
		before func(*http.ServeMux)
		after  func(*result, error)
	}{
		{
			name: "success",
			before: func(mux *http.ServeMux) {
				mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) {
					enc := json.NewEncoder(w)
					a.NoError(enc.Encode(&result{Foo: "bar"}))
				})
			},
			after: func(res *result, err error) {
				a.NoError(err)
				a.NotNil(res)
				a.Equal("bar", res.Foo)
			},
		},
		{
			name: "success with nil v",
			before: func(mux *http.ServeMux) {
				mux.HandleFunc("/nil", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				})
			},
			after: func(_ *result, err error) {
				a.NoError(err)
			},
		},
		{
			name: "error 4xx with JSON body",
			before: func(mux *http.ServeMux) {
				mux.HandleFunc("/bad", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
					enc := json.NewEncoder(w)
					a.NoError(enc.Encode(&testFaultError{Code: 400, Message: "bad request"}))
				})
			},
			after: func(_ *result, err error) {
				a.Error(err)
				a.Equal("bad request", err.Error())
			},
		},
		{
			name: "error 4xx with empty body",
			before: func(mux *http.ServeMux) {
				mux.HandleFunc("/empty", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				})
			},
			after: func(_ *result, err error) {
				a.Error(err)
				a.Equal("Not Found", err.Error())
			},
		},
		{
			// mirrors a real provider's rate-limit body, which carries a message
			// but no code; SetDefaults must backfill Code from the 429 status.
			name: "error 429 rate limited exposes HTTPStatusCode",
			before: func(mux *http.ServeMux) {
				mux.HandleFunc("/ratelimit", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"message": "Rate Limit Exceeded"}`))
				})
			},
			after: func(_ *result, err error) {
				a.Error(err)
				var f interface{ HTTPStatusCode() int }
				a.ErrorAs(err, &f)
				a.Equal(http.StatusTooManyRequests, f.HTTPStatusCode())
			},
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, svr := newClient(tt.before)
			defer svr.Close()

			var path string
			switch tt.name {
			case "success":
				path = "/ok"
			case "success with nil v":
				path = "/nil"
			case "error 4xx with JSON body":
				path = "/bad"
			case "error 4xx with empty body":
				path = "/empty"
			case "error 429 rate limited exposes HTTPStatusCode":
				path = "/ratelimit"
			}

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, svr.URL+path, nil)
			a.NoError(err)

			if tt.name == "success with nil v" {
				err = c.Do(req, nil)
				tt.after(nil, err)
			} else {
				var res result
				err = c.Do(req, &res)
				tt.after(&res, err)
			}
		})
	}
}

func TestDoDecodeErrors(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	tests := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "invalid JSON in error body",
			status: http.StatusBadRequest,
			body:   "not-json",
		},
		{
			name:   "invalid JSON in success body",
			status: http.StatusOK,
			body:   "not-json",
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, svr := newClient(func(mux *http.ServeMux) {
				mux.HandleFunc("/decode-err", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
				})
			})
			defer svr.Close()

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, svr.URL+"/decode-err", nil)
			a.NoError(err)
			var res struct{ Foo string }
			err = c.Do(req, &res)
			a.Error(err)
		})
	}
}

func TestDoNonJSONFault(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			a := assert.New(t)
			c, svr := newClient(func(mux *http.ServeMux) {
				mux.HandleFunc("/html", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/html")
					w.WriteHeader(status)
					_, _ = w.Write([]byte("<html><body>upstream error</body></html>"))
				})
			})
			defer svr.Close()

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, svr.URL+"/html", nil)
			a.NoError(err)
			var f *testFaultError
			a.ErrorAs(c.Do(req, &struct{}{}), &f)
			a.Equal(status, f.HTTPStatusCode())
			a.Equal(http.StatusText(status), f.Error())
		})
	}
}

func TestDoContextCancelled(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	c, svr := newClient(func(mux *http.ServeMux) {
		mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			w.WriteHeader(http.StatusOK)
		})
	})
	defer svr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, svr.URL+"/slow", nil)
	a.NoError(err)

	var res struct{}
	err = c.Do(req, &res)
	a.Error(err)
	a.Equal(context.Canceled, err)
}

func TestApplyRateLimiter(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	tests := []struct {
		name    string
		limiter *rate.Limiter
		wantErr bool
	}{
		{
			name:    "valid limiter",
			limiter: rate.NewLimiter(rate.Inf, 0),
			wantErr: false,
		},
		{
			name:    "nil limiter",
			limiter: nil,
			wantErr: true,
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := httpclient.New(func() *testFaultError { return &testFaultError{} })
			err := httpclient.ApplyRateLimiter(c, tt.limiter)
			if tt.wantErr {
				a.Error(err)
			} else {
				a.NoError(err)
			}
		})
	}
}

func TestApplyHTTPTracing(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	tests := []struct {
		name  string
		debug bool
	}{
		{name: "debug off", debug: false},
		{name: "debug on", debug: true},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := httpclient.New(func() *testFaultError { return &testFaultError{} })
			a.NoError(httpclient.ApplyHTTPTracing(c, tt.debug))
		})
	}
}

func TestApplyTransport(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	tests := []struct {
		name      string
		transport http.RoundTripper
		wantErr   bool
	}{
		{
			name:      "valid transport",
			transport: http.DefaultTransport,
			wantErr:   false,
		},
		{
			name:      "nil transport",
			transport: nil,
			wantErr:   true,
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := httpclient.New(func() *testFaultError { return &testFaultError{} })
			err := httpclient.ApplyTransport(c, tt.transport)
			if tt.wantErr {
				a.Error(err)
			} else {
				a.NoError(err)
			}
		})
	}
}

func TestApplyHTTPClient(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	tests := []struct {
		name    string
		client  *http.Client
		wantErr bool
	}{
		{
			name:    "valid client",
			client:  http.DefaultClient,
			wantErr: false,
		},
		{
			name:    "nil client",
			client:  nil,
			wantErr: true,
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := httpclient.New(func() *testFaultError { return &testFaultError{} })
			err := httpclient.ApplyHTTPClient(c, tt.client)
			if tt.wantErr {
				a.Error(err)
			} else {
				a.NoError(err)
			}
		})
	}
}

func TestApplyAutoRefresh(t *testing.T) {
	t.Parallel()
	a := assert.New(t)
	c := httpclient.New(func() *testFaultError { return &testFaultError{} })
	a.NoError(httpclient.ApplyAutoRefresh(context.Background(), c))
	a.NotNil(c.HTTP)
}

func TestDoReusesConnection(t *testing.T) {
	t.Parallel()
	a := assert.New(t)

	// a chunked body whose JSON value ends before the body does: the decoder
	// stops at the value and the body is closed early, which since go1.27 the
	// transport drains so the connection still returns to the pool
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			client, svr := newClient(func(mux *http.ServeMux) {
				mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"code":0,"message":"hi"}`))
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					// arrive after the decoder has finished with the value
					time.Sleep(20 * time.Millisecond)
					_, _ = w.Write([]byte("\n\n"))
				})
			})
			defer svr.Close()

			// with one connection allowed, each request waits for the last one's
			// connection to be either returned to the pool or closed
			a.NoError(httpclient.ApplyTransport(client, &http.Transport{MaxConnsPerHost: 1}))
			var reused []bool
			for range 3 {
				ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
					GotConn: func(info httptrace.GotConnInfo) { reused = append(reused, info.Reused) },
				})
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, svr.URL+"/", nil)
				a.NoError(err)
				_ = client.Do(req, &map[string]any{})
			}
			a.Equal([]bool{false, true, true}, reused)
		})
	}
}
