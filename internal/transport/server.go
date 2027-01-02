package transport

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/application"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"releasecontrol/internal/prodjwt"
	"releasecontrol/internal/workerconfig"
	"releasecontrol/web"
)

type Service interface {
	State(context.Context) (domain.State, error)
	Execute(context.Context, domain.Command) (any, error)
	Resume(context.Context, string) (any, error)
	Query(context.Context, string, string) (any, error)
}

type Options struct {
	LocalAdmin           bool
	Auth                 *auth.Manager
	Workers              *workerconfig.Authority
	RuntimeReporterToken string
	RuntimeReporterScope string
	ProdPromoterKeys     prodjwt.Keys
	ProdPromoterIssuer   string
	ProdPromoterAudience string
	ProdPromoterSubject  string
	ProdPromoterScope    string
	Token                string
	AllowedHosts         []string
}

func New(service Service, options Options) http.Handler {
	return newServer(service, options, nil)
}

type routeRegistrar interface {
	Handle(string, http.Handler)
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}

type observedMux struct {
	*http.ServeMux
	register func(string)
}

func (mux observedMux) Handle(pattern string, handler http.Handler) {
	mux.ServeMux.Handle(pattern, handler)
	if mux.register != nil {
		mux.register(pattern)
	}
}

func (mux observedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}

func newServer(service Service, options Options, register func(string)) http.Handler {
	mux := observedMux{http.NewServeMux(), register}
	var pluginServers *mcpPluginServers
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, map[string]string{"status": "ok", "mcp_tools_fingerprint": pluginServers.fingerprint()})
	})
	mux.HandleFunc("GET /api/products/{id}/supervisor-orchestrators", func(w http.ResponseWriter, r *http.Request) {
		v, err := service.Query(r.Context(), "list_supervisor_orchestrators", r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("GET /api/state", stateSnapshot(service))
	mux.HandleFunc("GET /api/ui-state", uiStateSnapshot(service))
	mux.HandleFunc("GET /api/statuses", func(w http.ResponseWriter, r *http.Request) {
		active, err := activePlugins(r.Context(), service)
		if err != nil {
			respond(w, nil, err)
			return
		}
		write(w, http.StatusOK, StatusSchemaWith(active, allPlugins(service)))
	})
	mux.HandleFunc("GET /api/schema", func(w http.ResponseWriter, r *http.Request) {
		active, err := activePlugins(r.Context(), service)
		if err != nil {
			respond(w, nil, err)
			return
		}
		write(w, http.StatusOK, CommandSchemaWith(active, allPlugins(service)))
	})
	mux.HandleFunc("GET /api/features/{id}/context", func(w http.ResponseWriter, r *http.Request) {
		v, e := service.Resume(r.Context(), r.PathValue("id"))
		respond(w, v, e)
	})
	mux.HandleFunc("GET /api/features/{id}/branch-state", featureBranchState(service))
	mux.HandleFunc("POST /api/commands", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			write(w, 415, map[string]string{"error": "Use Content-Type: application/json"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var c domain.Command
		if e := dec.Decode(&c); e != nil {
			write(w, 400, map[string]string{"error": "Invalid command JSON: " + e.Error()})
			return
		}
		if e := dec.Decode(new(any)); e != io.EOF {
			write(w, 400, map[string]string{"error": "Expected one JSON object"})
			return
		}
		if err := validateRestorationTransportCommand(c); err != nil {
			write(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if !restorationAction(c.Action) {
			c.Actor = defaultActor(c.Actor)
		}
		if err := commandPluginOff(r.Context(), service, c.Action); err != nil {
			respond(w, nil, err)
			return
		}
		v, e := service.Execute(r.Context(), c)
		respond(w, v, e)
	})
	workerMux := observedMux{http.NewServeMux(), register}
	registerWorkerRoutes(workerMux, service, options)
	promoterMux := prodPromoterRoutes(service, options, register)
	owned := ownedRouteRegistrar{mux, service}
	registerBuildRoutes(owned, service)
	registerPipelineRoutes(owned, service)
	registerPluginRoutes(mux, service)
	registerMergeRequestRoutes(owned, service)
	registerSignatureRoutes(owned, service)
	registerDeploymentRoutes(owned, service)
	registerWorkerHistoryRoutes(owned, service)
	registerQueryRoutes(owned, service)
	registerBackupRoutes(mux, service)
	registerReviewRoutes(mux, service)
	registerFlowRoutes(owned, service)
	registerWorkspaceRoutes(mux, service)
	registerLocalGitRoutes(mux, service)
	registerAgentGuideRoutes(mux, service)
	initial, err := activePlugins(context.Background(), service)
	if err != nil {
		slog.Warn("initial plugin catalogue read failed", "error", err)
	}
	server := configureMCP(owned, service, options, agentguide.Instructions, initial)
	var mcpHandler http.Handler
	mcpHandler = mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return pluginServers.serverFor(r.Context()) }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 12 << 20})
	registerCodeMode(mux, server, mcpHandler)
	pluginServers = newMCPPluginServers(service, initial, server, func(active []plugin.Plugin) *mcp.Server {
		variant := configureMCP(discardRoutes{}, service, options, agentguide.Instructions, active)
		registerCodeMode(discardRoutes{}, variant, mcpHandler)
		return variant
	})
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/", http.FileServer(http.FS(web.FS)))
	var control http.Handler = mux
	if options.Auth != nil {
		control = options.Auth.Wrap(control)
	}
	return protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/public/prod-signatures/") {
			mux.ServeHTTP(w, r)
			return
		}
		if promoterTokenValid(r, options) {
			if r.Method == http.MethodPost && (r.URL.Path == "/api/prod-promotions/claim" || strings.HasPrefix(r.URL.Path, "/api/prod-promotions/") && (strings.HasSuffix(r.URL.Path, "/result") || strings.HasSuffix(r.URL.Path, "/heartbeat"))) {
				ctx := auth.WithPrincipal(r.Context(), auth.Principal{ID: "service/prod-promoter", Kind: "service"})
				promoterMux.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			write(w, 403, map[string]string{"error": "promoter credential restricted to promotion claim and result"})
			return
		}
		if isRuntimeReporter(r, options) {
			runtimeReportPost(service, options).ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{ID: "service/prod-runtime-reporter", Kind: "service"})))
			return
		}
		if workerEndpoint(r.URL.Path) {
			workerMux.ServeHTTP(w, r)
			return
		}
		if options.LocalAdmin {
			r = r.WithContext(auth.WithLocalAdmin(r.Context()))
		}
		control.ServeHTTP(w, r)
	}), options)
}

// registeredToolsFingerprint hashes only the public MCP tool catalogue. It deliberately
// excludes handlers, credentials and process state.
func registeredToolsFingerprint(server *mcp.Server) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "CatalogReader", Version: "1"}, nil)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		panic("list MCP tools: " + err.Error())
	}
	defer serverSession.Close()
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		panic("list MCP tools: " + err.Error())
	}
	defer clientSession.Close()
	var tools []*mcp.Tool
	var cursor string
	for {
		page, err := clientSession.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			panic("list MCP tools: " + err.Error())
		}
		tools = append(tools, page.Tools...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	canonical := make([]struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		InputSchema any    `json:"input_schema"`
	}, 0, len(tools))
	for _, tool := range tools {
		canonical = append(canonical, struct {
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
			InputSchema any    `json:"input_schema"`
		}{tool.Name, tool.Description, tool.InputSchema})
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		panic("encode MCP tool catalogue: " + err.Error())
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func NewLocalMCP(service Service) *mcp.Server {
	active, _ := activePlugins(context.Background(), service)
	server := configureMCP(discardRoutes{}, service, Options{}, agentguide.LocalInstructions, active)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			return next(auth.WithLocalAdmin(ctx), method, request)
		}
	})
	return server
}

type discardRoutes struct{}

func (discardRoutes) Handle(string, http.Handler)                                 {}
func (discardRoutes) HandleFunc(string, func(http.ResponseWriter, *http.Request)) {}

func configureMCP(mux routeRegistrar, service Service, options Options, instructions string, active []plugin.Plugin) *mcp.Server {
	instructions = pluginInstructions(instructions, active, allPlugins(service))
	server := mcp.NewServer(&mcp.Implementation{Name: "release-control", Version: "0.1.0"}, &mcp.ServerOptions{Instructions: instructions})
	registerProdPromotions(mux, server, service)
	registerRuntimeReports(mux, server, service, options)
	registerStateNavigationTool(server, service)
	registerRetrieval(mux, server, service)
	registerCodeIndex(mux, server, service)
	registerBuildTools(server, service)
	registerPipelineTool(server, service, active)
	registerPluginTool(server, service)
	registerMergeRequestTool(server, service)
	registerSignatureTools(server, service)
	registerDeploymentTools(server, service)
	registerWorkerHistoryTool(server, service)
	mcp.AddTool(server, &mcp.Tool{Name: "resume", Description: "Bounded feature summary and recent memory excerpts (32 KiB maximum). Use graph/text search for relevant evidence; full operator history stays at the HTTP feature context endpoint."}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		FeatureID string `json:"feature_id" jsonschema:"Feature ID to resume"`
	}) (*mcp.CallToolResult, any, error) {
		if compact, ok := service.(interface {
			ResumeSummary(context.Context, string) (any, error)
		}); ok {
			v, e := compact.ResumeSummary(ctx, in.FeatureID)
			return nil, v, e
		}
		return nil, nil, errors.New("bounded feature summary reader required; full context is available through the operator HTTP endpoint")
	})
	mcp.AddTool(server, &mcp.Tool{Name: "execute", Description: executeDescription(active, allPlugins(service)), InputSchema: CommandSchemaWith(active, allPlugins(service))}, func(ctx context.Context, request *mcp.CallToolRequest, in domain.Command) (*mcp.CallToolResult, any, error) {
		// SDK schema normalization traverses generic maps via float64. Preserve
		// the raw integer CAS before dispatching the shared command.
		if err := json.Unmarshal(request.Params.Arguments, &in); err != nil {
			return nil, nil, err
		}
		if err := validateRestorationTransportCommand(in); err != nil {
			return nil, nil, err
		}
		if !restorationAction(in.Action) {
			in.Actor = defaultActor(in.Actor)
		}
		v, e := service.Execute(ctx, in)
		return nil, v, e
	})
	mcp.AddTool(server, &mcp.Tool{Name: "get_status_schema", Description: "Controlled status catalog and allowed lifecycle transitions. Server-owned statuses cannot be assigned by clients; readiness checks still apply."}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
		return nil, StatusSchemaWith(active, allPlugins(service)), nil
	})
	_, deliveryOwned := pluginOwned(allPlugins(service), "tool", "get_environment_state")
	registerProviderTools(server, service, !deliveryOwned || pluginActive(active, "delivery"))
	registerBackupTools(server, service)
	registerReviewTools(server, service)
	registerFlowTools(server, service)
	registerWorkspaceTools(server, service)
	registerLocalGitTools(server, service)
	registerAgentGuideTools(server, service, instructions, active)
	var removed []string
	for _, p := range allPlugins(service) {
		if !pluginActive(active, p.ID) {
			removed = append(removed, p.Owns.Tools...)
		}
	}
	server.RemoveTools(removed...)
	server.AddReceivingMiddleware(removedToolMiddleware(allPlugins(service), active))
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return executeValidationMiddleware(next, allPlugins(service), active)
	})
	return server
}

func executeValidationMiddleware(next mcp.MethodHandler, all, active []plugin.Plugin) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, request)
		if method != "tools/call" || err != nil {
			return result, err
		}
		call, ok := request.(*mcp.CallToolRequest)
		if !ok || call.Params == nil || (call.Params.Name != "execute" && call.Params.Name != "list_pipelines") {
			return result, nil
		}
		toolResult, ok := result.(*mcp.CallToolResult)
		if !ok || !toolResult.IsError || len(toolResult.Content) == 0 {
			return result, nil
		}
		text, ok := toolResult.Content[0].(*mcp.TextContent)
		if !ok || !strings.HasPrefix(text.Text, `validating "arguments":`) {
			return result, nil
		}
		message := executeValidationMessageFor(call.Params.Name, call.Params.Arguments, active, all)
		if message == "" {
			return result, nil
		}
		toolResult.Content = []mcp.Content{&mcp.TextContent{Text: message}}
		return toolResult, nil
	}
}

// executeValidationMessage checks the arguments against the rule of their action
// alone. The whole schema is one oneOf and never names the wrong field.
func executeValidationMessageFor(tool string, raw json.RawMessage, active, all []plugin.Plugin) string {
	var input map[string]any
	if json.Unmarshal(raw, &input) != nil {
		return ""
	}
	var name string
	if tool == "execute" {
		name, _ = input["action"].(string)
	} else {
		name, _ = input["source"].(string)
	}
	if tool == "list_pipelines" && name == "rcp" && !pluginActive(active, "builds") {
		if p, owned := pluginOwned(all, "tool", "queue_build"); owned {
			return offPlugin(p).Error()
		}
	}
	for _, p := range all {
		if slices.ContainsFunc(active, func(on plugin.Plugin) bool { return on.ID == p.ID }) {
			continue
		}
		if tool == "execute" && (slices.Contains(p.Owns.Commands, name) || slices.ContainsFunc(p.Actions, func(a plugin.Action) bool { return a.Name == name })) || tool == "list_pipelines" && p.Pipelines != nil && p.Pipelines.Name == name {
			return plugin.OffText(p)
		}
	}
	if tool != "execute" {
		return ""
	}
	action, _ := input["action"].(string)
	variants, _ := CommandSchemaWith(active, all)["oneOf"].([]any)
	for _, variant := range variants {
		properties := variant.(map[string]any)["properties"].(map[string]any)
		if properties["action"].(map[string]any)["const"] != action {
			continue
		}
		encoded, err := json.Marshal(variant)
		if err != nil {
			return ""
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(encoded, &schema); err != nil {
			return ""
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return ""
		}
		if err := resolved.Validate(input); err != nil {
			return boundedText(action+": "+strings.TrimPrefix(err.Error(), "validating root: "), 400)
		}
		return ""
	}
	return fmt.Sprintf("unknown action %q", boundedText(action, 64))
}

func boundedText(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

func respond(w http.ResponseWriter, v any, err error) {
	if err == nil {
		write(w, 200, v)
		return
	}
	code := http.StatusInternalServerError
	message := "Internal error"
	switch {
	case errors.Is(err, auth.ErrForbidden):
		code = http.StatusForbidden
		message = "Forbidden"
	case errors.Is(err, application.ErrNotFound):
		code = 404
		message = err.Error()
	case errors.Is(err, application.ErrConflict):
		code = http.StatusConflict
		message = err.Error()
	case errors.Is(err, application.ErrValidation):
		code = 422
		message = err.Error()
	default:
		slog.Error("request failed", "error", err)
	}
	write(w, code, map[string]string{"error": message})
}
func write(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func protect(next http.Handler, o Options) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		host := r.Host
		if h, _, e := net.SplitHostPort(host); e == nil {
			host = h
		}
		allowed := host == "localhost" || net.ParseIP(host).IsLoopback()
		for _, h := range o.AllowedHosts {
			if strings.EqualFold(host, h) {
				allowed = true
			}
		}
		if !allowed {
			write(w, 403, map[string]string{"error": "Host not allowed; configure ALLOWED_HOSTS"})
			return
		}
		if promoterTokenValid(r, o) {
			if r.Method != http.MethodPost || !(r.URL.Path == "/api/prod-promotions/claim" || strings.HasPrefix(r.URL.Path, "/api/prod-promotions/") && (strings.HasSuffix(r.URL.Path, "/result") || strings.HasSuffix(r.URL.Path, "/heartbeat"))) {
				write(w, 403, map[string]string{"error": "promoter credential restricted to promotion claim and result"})
				return
			}
		}
		authNavigation := o.Auth != nil && o.Auth.Enabled() && r.Method == http.MethodGet && (r.URL.Path == "/auth/login" || r.URL.Path == "/auth/callback")
		if origin := r.Header.Get("Origin"); origin != "" && !authNavigation {
			u, e := url.Parse(origin)
			if e != nil || u.Host != r.Host || (u.Scheme != "http" && u.Scheme != "https") {
				write(w, 403, map[string]string{"error": "Cross-origin requests are not allowed"})
				return
			}
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" && !authNavigation {
			write(w, 403, map[string]string{"error": "Cross-site requests are not allowed"})
			return
		}
		if isRuntimeReporter(r, o) && (r.Method != http.MethodPost || r.URL.Path != "/api/runtime-reports") {
			write(w, 403, map[string]string{"error": "reporter credential restricted to runtime reports"})
			return
		}
		if o.Workers != nil && o.Workers.IsWorkerToken(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) && !workerEndpoint(r.URL.Path) {
			write(w, 401, map[string]string{"error": "worker credential restricted to worker channel"})
			return
		}
		publicSignature := r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/public/prod-signatures/")
		promoter := promoterTokenValid(r, o)
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			w.Header().Set("Cache-Control", "no-store")
			if !publicSignature && !promoter && !isRuntimeReporter(r, o) && !workerEndpoint(r.URL.Path) && (o.Auth == nil || !o.Auth.Enabled()) && o.Token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+o.Token)) != 1 {
				write(w, 401, map[string]string{"error": "Bearer token required"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Attribution is not authentication. Explicit agent identifiers retain provenance.
func defaultActor(actor string) string {
	if strings.TrimSpace(actor) == "" {
		return "agent"
	}
	return actor
}

func isRuntimeReporter(r *http.Request, o Options) bool {
	return o.RuntimeReporterToken != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+o.RuntimeReporterToken)) == 1
}

func promoterTokenValid(r *http.Request, o Options) bool {
	if len(o.ProdPromoterKeys) == 0 {
		return false
	}
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return false
	}
	return prodjwt.Verify(strings.TrimPrefix(h, "Bearer "), o.ProdPromoterKeys, prodjwt.Config{Issuer: o.ProdPromoterIssuer, Audience: o.ProdPromoterAudience, Subject: o.ProdPromoterSubject}) == nil
}
