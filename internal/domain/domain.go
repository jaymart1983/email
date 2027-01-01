// Package domain implements the Gmail-style household email server, Telnyx v2 Email API
// transport, per-user & shared mailboxes, search, labels, filter rules, AI helpers, and MCP tools.
package domain

import (
	"net/http"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
)

// Register wires all custom email HTTP routes, Telnyx webhook, and MCP tools into the platform server.
func Register(mux *http.ServeMux, authSvc *auth.Service, authStore auth.Store, mcpSrv *mcp.Server, svc *Service, telnyxPublicKey string, allowDevSim bool) {
	if svc == nil {
		svc = NewService(Options{AuthStore: authStore})
	} else if svc.authStore == nil && authStore != nil {
		svc.SetAuthStore(authStore)
	}
	svc.RegisterHTTPRoutes(mux, authSvc, telnyxPublicKey, allowDevSim)
	svc.RegisterMCPTools(mcpSrv, authStore)
}
