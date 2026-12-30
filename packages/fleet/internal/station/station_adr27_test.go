package station

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestClient_DoJSON_RetriesTransientECONNREFUSED(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema_version":1,"ok":true,"pid":42,"socket":"test.sock"}`))
	}))
	defer srv.Close()

	var attempts atomic.Int32
	client := &Client{
		socketPath: "test.sock",
		httpClient: &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					n := attempts.Add(1)
					if n <= 2 {
						return nil, &net.OpError{
							Op:  "dial",
							Net: "unix",
							Err: syscall.ECONNREFUSED,
						}
					}
					var d net.Dialer
					return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
				},
			},
		},
	}

	h, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health() failed after transient ECONNREFUSED: %v (attempts=%d)", err, attempts.Load())
	}
	if !h.OK || h.PID != 42 {
		t.Fatalf("Health() = %+v, want OK=true PID=42", h)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3 (2 ECONNREFUSED + 1 success)", got)
	}
}

func TestClient_DoJSON_DoesNotRetryENOENT(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	client := &Client{
		socketPath: "missing.sock",
		httpClient: &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					attempts.Add(1)
					return nil, &net.OpError{
						Op:  "dial",
						Net: "unix",
						Err: syscall.ENOENT,
					}
				},
			},
		},
	}

	_, err := client.Health(context.Background())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Health() err = %v, want ErrUnavailable", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (ENOENT must fail fast)", got)
	}
}
