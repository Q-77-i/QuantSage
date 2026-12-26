package httpapi

import "testing"

// TestHealthEndpointsAcceptHead guards the S4c CLB health check: Aliyun CLB
// probes HTTP backends with HEAD by default, while the API routes originally
// accepted only GET and answered 405 (leaving both backends unhealthy).
func TestHealthEndpointsAcceptHead(t *testing.T) {
	env := newTestEnv(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		for _, method := range []string{"GET", "HEAD"} {
			status, body, raw := env.do(method, path, "", "", nil)
			if status != 200 {
				t.Fatalf("%s %s status=%d body=%s, want 200", method, path, status, raw)
			}
			if method == "HEAD" {
				if len(raw) != 0 {
					t.Fatalf("HEAD %s returned a body: %q", path, raw)
				}
				continue
			}
			if body["status"] == nil {
				t.Fatalf("GET %s body missing status: %s", path, raw)
			}
		}
	}
}
