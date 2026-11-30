package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestRouteTableFailsWithoutRoles(t *testing.T) {
	bad := append(slices.Clone(routes), route{"GET /v1/nobody", nil, (*Server).whoami})
	err := checkRoutes(bad)
	if err == nil || !strings.Contains(err.Error(), "/v1/nobody") {
		t.Fatalf("checkRoutes with a route without roles = %v, want an error naming it", err)
	}
	if err := checkRoutes([]route{{"GET /x", []string{"admin"}, (*Server).whoami}}); err == nil {
		t.Fatal("checkRoutes accepted an unknown role")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("mux served a route table with a route without roles")
		}
	}()
	(&Server{}).mux(bad).ServeHTTP(nil, &http.Request{})
}
