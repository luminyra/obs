// Command tenant adds the tenant of each request to its log records: an
// authentication middleware stores the tenant in the request context, and
// every handler's log records pick it up without passing it along. See the
// telemetry module for adding OpenTelemetry trace and span IDs.
package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/luminyra/obs"
)

type tenantKey struct{}

// tenantAttrs reads the tenant that authenticate stored in the context.
func tenantAttrs(ctx context.Context) []slog.Attr {
	if id, ok := ctx.Value(tenantKey{}).(string); ok {
		return []slog.Attr{slog.String("tenant", id)}
	}
	return nil
}

// authenticate resolves the tenant of the caller. A real service would
// verify a token; this one trusts the X-Tenant header.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant := r.Header.Get("X-Tenant")
		if tenant == "" {
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tenantKey{}, tenant)))
	})
}

func main() {
	logger := slog.New(obs.NewHandler(slog.NewJSONHandler(os.Stdout, nil), tenantAttrs))

	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
		logger.InfoContext(r.Context(), "order received", "order_id", 42)
		// An attribute set in the call takes precedence over the context.
		logger.InfoContext(r.Context(), "acting for another tenant", "tenant", "globex")
		w.WriteHeader(http.StatusCreated)
	})
	server := httptest.NewServer(authenticate(mux))
	defer server.Close()

	req, err := http.NewRequest(http.MethodPost, server.URL+"/orders", nil)
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("X-Tenant", "acme")
	res, err := server.Client().Do(req)
	if err != nil {
		log.Fatal(err)
	}
	res.Body.Close()
	fmt.Println(res.Status)
}
