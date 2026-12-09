package obs_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/luminyra/obs"
)

// textHandler writes text records without the time, to keep the output stable.
func textHandler() slog.Handler {
	return slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
}

type tenantKey struct{}

// tenantAttrs reads the tenant that an authentication middleware stored in
// the request context.
func tenantAttrs(ctx context.Context) []slog.Attr {
	if id, ok := ctx.Value(tenantKey{}).(string); ok {
		return []slog.Attr{slog.String("tenant", id)}
	}
	return nil
}

func ExampleLogMiddleware() {
	logger := slog.New(obs.LogMiddleware(tenantAttrs)(textHandler()))
	ctx := context.WithValue(context.Background(), tenantKey{}, "acme")

	logger.InfoContext(ctx, "created", "items", 3)
	logger.WithGroup("payment").InfoContext(ctx, "charged", "amount", 120)
	logger.InfoContext(context.Background(), "no tenant")
	// Output:
	// level=INFO msg=created items=3 tenant=acme
	// level=INFO msg=charged tenant=acme payment.amount=120
	// level=INFO msg="no tenant"
}

func ExampleNewHandler() {
	logger := slog.New(obs.NewHandler(textHandler(), tenantAttrs))
	ctx := context.WithValue(context.Background(), tenantKey{}, "acme")

	// An attribute the caller sets explicitly takes precedence.
	logger.InfoContext(ctx, "impersonating", "tenant", "globex")
	// Output:
	// level=INFO msg=impersonating tenant=globex
}

func ExampleNewHandler_orderRequest() {
	logger := slog.New(obs.NewHandler(textHandler(), tenantAttrs))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
		logger.InfoContext(r.Context(), "order received", "order_id", 42)
		logger.InfoContext(r.Context(), "acting for another tenant", "tenant", "globex")
		w.WriteHeader(http.StatusCreated)
	})

	// The authentication middleware has already identified the tenant.
	ctx := context.WithValue(context.Background(), tenantKey{}, "acme")
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/orders", nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	fmt.Println(response.Code)
	// Output:
	// level=INFO msg="order received" order_id=42 tenant=acme
	// level=INFO msg="acting for another tenant" tenant=globex
	// 201
}
