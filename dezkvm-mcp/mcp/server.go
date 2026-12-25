// Package mcp is a Model Context Protocol server that lets an AI agent see the
// screen of another computer and use its keyboard and mouse.
//
// It speaks the Streamable HTTP transport on a single endpoint and answers
// every POST with plain JSON. There are no sessions and nothing is ever pushed
// to the client, which is all a tools-only server needs.
//
// Two generations of the protocol are in use and both are served:
//
//   - up to 2025-11-25 a client opens with an "initialize" handshake
//   - from 2026-07-28 there is no handshake, every request carries its
//     protocol version in params._meta and in the HTTP headers
//
// https://modelcontextprotocol.io/specification
package mcp

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"dezkvm-mcp/ch9329"
)

const (
	// Path is where Handler serves the MCP endpoint.
	Path = "/mcp"
	// Version of this program.
	Version = "1.0.0"

	serverName     = "dezkvm-mcp"
	modernVersion  = "2026-07-28"
	maxRequestSize = 1 << 20
	toolListTTL    = 5 * time.Minute
)

// legacyVersions are the handshake based revisions, newest first. 2025-03-26
// also allows request batches; no known client sends them and they were removed
// again in the next revision, so a batch is answered with an error.
var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

/* JSON-RPC and MCP error codes */
const (
	codeParseError         = -32700
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeHeaderMismatch     = -32020
	codeUnsupportedVersion = -32022
)

// Screen is the picture of the remote computer, implemented by capture.Video.
type Screen interface {
	Frame(ctx context.Context, after time.Time) (jpeg []byte, err error)
	Size() (width, height int)
	Delay() time.Duration // how old the picture may be when a frame arrives
}

// Input is its keyboard and mouse, implemented by ch9329.Device.
type Input interface {
	Info() (ch9329.Info, error)
	Keyboard(modifiers byte, keys ...byte) error
	MouseAbsolute(x, y int, buttons byte) error
	MouseRelative(dx, dy int8, buttons byte, wheel int8) error
	Reset() error
	ReleaseAll() error
}

// Sound is what it plays, implemented by capture.Audio.
type Sound interface {
	Record(ctx context.Context, duration time.Duration) ([]int16, error)
}

// Server answers MCP requests by looking at the screen and using the input.
type Server struct {
	screen Screen
	input  Input
	sound  Sound // nil without an audio device
	token  string

	tools         []tool
	relativeTools []tool

	// busy is held for the duration of a tool call. Agents like to fire several
	// calls at once, and two of them typing together would mix up their text.
	busy chan struct{}

	access context.Context // ends when the server closes
	revoke context.CancelFunc

	mu         sync.Mutex
	client     string    // who connected last
	lastInput  time.Time // a screenshot has to be newer than this
	viewWidth  int       // size of the last screenshot, which is what the
	viewHeight int       // agent's coordinates refer to
}

// New creates the server. sound may be nil, then there is no tool to listen.
func New(screen Screen, input Input, sound Sound, token string) *Server {
	s := &Server{screen: screen, input: input, sound: sound, token: token, busy: make(chan struct{}, 1)}
	s.access, s.revoke = context.WithCancel(context.Background())
	s.tools = allTools
	if sound == nil {
		s.tools = slices.DeleteFunc(slices.Clone(allTools), func(t tool) bool { return t.Name == "listen" })
	}
	s.relativeTools = makeRelative(s.tools)
	return s
}

// Handler serves the MCP endpoint and the page for watching the agent.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(Path, s.serveMCP)
	mux.HandleFunc("GET /view", s.serveViewPage)
	mux.HandleFunc("GET /stream", s.serveStream)
	return mux
}

// Close interrupts what an agent is doing right now, waits until that is over
// and releases all keys and buttons.
func (s *Server) Close() {
	s.revoke()
	s.busy <- struct{}{} // never given back, nothing may start after this
	if err := s.input.ReleaseAll(); err != nil {
		log.Printf("Could not release the remote keyboard and mouse: %v", err)
	}
}

/* ---------------------------------------------------------------------------
   Access control
--------------------------------------------------------------------------- */

// authorize decides whether a request may talk to the server at all.
func (s *Server) authorize(req *http.Request) (status int, reason string) {
	// Only browsers send an Origin. One that is not our own means some website is
	// trying to reach the KVM through the user's browser.
	if origin := req.Header.Get("Origin"); origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(parsed.Host, req.Host) {
			return http.StatusForbidden, "requests from other websites are not allowed"
		}
	}

	scheme, token, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || !s.isToken(strings.TrimSpace(token)) {
		return http.StatusUnauthorized, "missing or wrong access token. Copy the settings dezkvm-mcp shows in its terminal window again."
	}
	return http.StatusOK, ""
}

func (s *Server) isToken(token string) bool {
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}

/* ---------------------------------------------------------------------------
   JSON-RPC over HTTP
--------------------------------------------------------------------------- */

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`

	status int // HTTP status to send it with
}

type clientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// rpcParams is the union of the parameters of every supported method.
type rpcParams struct {
	/* tools/call */
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`

	/* initialize */
	ProtocolVersion string     `json:"protocolVersion"`
	ClientInfo      clientInfo `json:"clientInfo"`

	/* every request since 2026-07-28 */
	Meta struct {
		ProtocolVersion string          `json:"io.modelcontextprotocol/protocolVersion"`
		ClientInfo      clientInfo      `json:"io.modelcontextprotocol/clientInfo"`
		Capabilities    json.RawMessage `json:"io.modelcontextprotocol/clientCapabilities"`
	} `json:"_meta"`
}

func (s *Server) serveMCP(w http.ResponseWriter, req *http.Request) {
	status, reason := s.authorize(req)
	if status != http.StatusOK {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		reply(w, nil, nil, &rpcError{Code: codeInvalidRequest, Message: reason, status: status})
		return
	}

	// GET would open a server-to-client stream and DELETE would end a session.
	// There is neither here, and 405 is how the protocol says so.
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		reply(w, nil, nil, &rpcError{Code: codeInvalidRequest, Message: "POST required", status: http.StatusMethodNotAllowed})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxRequestSize))
	if err != nil {
		reply(w, nil, nil, &rpcError{Code: codeParseError, Message: err.Error(), status: http.StatusBadRequest})
		return
	}

	var msg rpcMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		reply(w, nil, nil, &rpcError{Code: codeParseError, Message: "the body has to be a single JSON-RPC message: " + err.Error(), status: http.StatusBadRequest})
		return
	}
	if msg.JSONRPC != "2.0" || msg.Method == "" || bytes.Equal(msg.ID, []byte("null")) {
		reply(w, nil, nil, &rpcError{Code: codeInvalidRequest, Message: "not a JSON-RPC 2.0 request", status: http.StatusBadRequest})
		return
	}
	if msg.ID == nil {
		// A notification, such as notifications/initialized. None of them
		// matter to a server without sessions.
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// Stop working when the client hangs up or this program ends
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	defer context.AfterFunc(s.access, cancel)()

	ctx, err = withCoordinates(ctx, req.URL.Query())
	if err != nil {
		reply(w, msg.ID, nil, &rpcError{Code: codeInvalidRequest, Message: err.Error(), status: http.StatusBadRequest})
		return
	}

	result, rpcErr := s.dispatch(ctx, req.Header, &msg)
	reply(w, msg.ID, result, rpcErr)
}

func reply(w http.ResponseWriter, id json.RawMessage, result map[string]any, rpcErr *rpcError) {
	response := rpcResponse{JSONRPC: "2.0", ID: id, Error: rpcErr}
	status := http.StatusOK
	if rpcErr != nil {
		status = rpcErr.status
	} else {
		response.Result = result
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Printf("MCP: failed to write the response: %v", err)
	}
}

func (s *Server) dispatch(ctx context.Context, header http.Header, msg *rpcMessage) (map[string]any, *rpcError) {
	var params rpcParams
	if len(msg.Params) > 0 {
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: " + err.Error(), status: http.StatusBadRequest}
		}
	}

	// The handshake only exists in the older revisions, whatever the headers say
	if msg.Method == "initialize" {
		return s.initialize(ctx, &params), nil
	}

	modern, rpcErr := checkVersion(header, msg.Method, &params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if modern {
		s.noteClient(params.Meta.ClientInfo)
	}

	var result map[string]any
	switch {
	case msg.Method == "tools/list":
		result = map[string]any{"tools": s.toolsFor(ctx)}
	case msg.Method == "tools/call":
		result, rpcErr = s.callTool(ctx, params.Name, params.Arguments)
	case msg.Method == "server/discover" && modern:
		result = map[string]any{
			"supportedVersions": supportedVersions(),
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"instructions":      instructionsFor(ctx),
		}
	case msg.Method == "ping" && !modern:
		result = map[string]any{}
	default:
		rpcErr = &rpcError{Code: codeMethodNotFound, Message: "method not found: " + msg.Method, status: http.StatusOK}
		if modern {
			rpcErr.status = http.StatusNotFound
		}
	}
	if rpcErr != nil {
		return nil, rpcErr
	}

	if modern {
		result["resultType"] = "complete"
		result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": serverInfo()}
		if msg.Method != "tools/call" {
			result["ttlMs"] = toolListTTL.Milliseconds()
			result["cacheScope"] = "private"
		}
	}
	return result, nil
}

func (s *Server) initialize(ctx context.Context, params *rpcParams) map[string]any {
	s.noteClient(params.ClientInfo)

	// Agree to what the client asked for, or counter with the newest version
	version := params.ProtocolVersion
	if !slices.Contains(legacyVersions, version) {
		version = legacyVersions[0]
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      serverInfo(),
		"instructions":    instructionsFor(ctx),
	}
}

// checkVersion tells the two protocol generations apart and rejects requests
// that belong to neither, in the way the respective specification asks for.
func checkVersion(header http.Header, method string, params *rpcParams) (modern bool, rpcErr *rpcError) {
	headerVersion := header.Get("MCP-Protocol-Version")
	metaVersion := params.Meta.ProtocolVersion

	if metaVersion == "" && (headerVersion == "" || slices.Contains(legacyVersions, headerVersion)) {
		return false, nil
	}

	fail := func(code int, format string, args ...any) (bool, *rpcError) {
		return true, &rpcError{Code: code, Message: fmt.Sprintf(format, args...), status: http.StatusBadRequest}
	}

	requested := metaVersion
	if requested == "" {
		requested = headerVersion
	}
	if requested != modernVersion {
		_, rpcErr := fail(codeUnsupportedVersion, "Unsupported protocol version")
		rpcErr.Data = map[string]any{"supported": supportedVersions(), "requested": requested}
		return true, rpcErr
	}
	if metaVersion == "" || params.Meta.Capabilities == nil {
		return fail(codeInvalidParams, "params._meta has to carry io.modelcontextprotocol/protocolVersion and io.modelcontextprotocol/clientCapabilities")
	}
	if headerVersion != metaVersion {
		return fail(codeHeaderMismatch, "Header mismatch: MCP-Protocol-Version header value %q does not match body value %q", headerVersion, metaVersion)
	}
	if got := header.Get("Mcp-Method"); got != method {
		return fail(codeHeaderMismatch, "Header mismatch: Mcp-Method header value %q does not match body value %q", got, method)
	}
	if got := header.Get("Mcp-Name"); method == "tools/call" && got != params.Name {
		return fail(codeHeaderMismatch, "Header mismatch: Mcp-Name header value %q does not match body value %q", got, params.Name)
	}
	return true, nil
}

func supportedVersions() []string {
	return append([]string{modernVersion}, legacyVersions...)
}

func serverInfo() map[string]any {
	return map[string]any{"name": serverName, "title": "DezKVM-Go USB KVM", "version": Version}
}

// noteClient remembers who is connected, for the log.
func (s *Server) noteClient(client clientInfo) {
	if client.Name == "" {
		return
	}
	name := strings.TrimSpace(client.Name + " " + client.Version)
	if len(name) > 80 {
		name = strings.ToValidUTF8(name[:80], "")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != name {
		log.Printf("Connected: %s", name)
		s.client = name
	}
}

/* ---------------------------------------------------------------------------
   Tool calls
--------------------------------------------------------------------------- */

// content is one item of a tool result.
type content struct {
	Type     string `json:"type"` // text, image or audio
	Text     string `json:"text,omitempty"`
	Data     []byte `json:"data,omitempty"` // encoding/json turns this into base64
	MimeType string `json:"mimeType,omitempty"`
}

func textContent(format string, args ...any) content {
	return content{Type: "text", Text: fmt.Sprintf(format, args...)}
}

func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) (map[string]any, *rpcError) {
	index := slices.IndexFunc(s.tools, func(t tool) bool { return t.Name == name })
	if index < 0 {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool: " + name, status: http.StatusOK}
	}

	items, err := s.runTool(ctx, &s.tools[index], args)
	if err != nil {
		// Reported as a result rather than a protocol error, because only
		// results are guaranteed to reach the model so it can react.
		log.Printf("  failed: %v", err)
		items = []content{textContent("%s", err.Error())}
	}
	return map[string]any{"content": items, "isError": err != nil}, nil
}

func (s *Server) runTool(ctx context.Context, t *tool, args json.RawMessage) ([]content, error) {
	select {
	case s.busy <- struct{}{}:
		defer func() { <-s.busy }()
	case <-ctx.Done():
		return nil, errStopped
	}

	// The user follows along in the terminal. What gets typed is left out on
	// purpose, it may well be a password.
	if t.Name == "type_text" {
		log.Print(t.Name)
	} else {
		log.Printf("%s %s", t.Name, bytes.TrimSpace(args))
	}

	defer func() {
		if !t.Annotations.ReadOnly {
			s.mu.Lock()
			s.lastInput = time.Now()
			s.mu.Unlock()
		}
	}()
	return t.run(s, ctx, args)
}

var errStopped = errors.New("the client cancelled the action, or the user closed dezkvm-mcp")
