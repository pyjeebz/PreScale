// Package mcp serves PreScale to coding agents over the Model Context Protocol: one
// JSON-RPC message on each line of stdin and stdout.
//
// There are two kinds of client. From version 2026-07-28 on, every request says which
// version it uses, in _meta. Before that, the two sides agreed on one at the start, with
// an initialize request. This server answers both.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/pyjeebz/prescale/internal/runner"
)

// current is the version that has no handshake.
const current = "2026-07-28"

// handshake lists the versions a client can ask for with initialize, newest first.
// Versions before these don't have structured results.
var handshake = []string{"2025-11-25", "2025-06-18"}

// JSON-RPC and MCP error codes.
const (
	codeParse       = -32700
	codeRequest     = -32600
	codeMethod      = -32601
	codeParams      = -32602
	codeBadVersion  = -32022
	toolListForMS   = 3_600_000 // the tools only change when PreScale is updated
	metaVersion     = "io.modelcontextprotocol/protocolVersion"
	metaServer      = "io.modelcontextprotocol/serverInfo"
	metaClientsSide = "io.modelcontextprotocol/clientCapabilities"
)

// Server answers one client about one project.
type Server struct {
	Version string
	// Open loads the project's settings and recordings. It is called again for each tool
	// call, because an agent edits files in between.
	Open func() (*runner.Runner, error)

	greeted bool               // the client sent initialize
	stop    context.CancelFunc // ends everything
	work    sync.WaitGroup     // tool calls that haven't ended

	mu    sync.Mutex // guards what is below
	out   io.Writer
	err   error            // from writing to out
	calls map[string]*call // tool calls that still owe an answer, by request ID
	busy  bool             // a run is going, or its app is being stopped
}

// call is one tools/call request.
type call struct {
	request
	ctx    context.Context
	cancel context.CancelFunc
	silent bool // the client doesn't want to hear about it any more
	steps  int  // progress messages sent
}

// message is anything a client sends.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// params has the fields we use, from every kind of message.
type params struct {
	Meta struct {
		Version       *string         `json:"io.modelcontextprotocol/protocolVersion"`
		Capabilities  map[string]any  `json:"io.modelcontextprotocol/clientCapabilities"`
		ProgressToken json.RawMessage `json:"progressToken"`
	} `json:"_meta"`
	ProtocolVersion string                     `json:"protocolVersion"` // initialize
	Name            string                     `json:"name"`            // tools/call
	Arguments       map[string]json.RawMessage `json:"arguments"`
	RequestID       json.RawMessage            `json:"requestId"` // notifications/cancelled
}

// request is a message that needs an answer.
type request struct {
	id       json.RawMessage
	stateful bool // from a client that uses the handshake
	params   params
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Serve answers messages from in until it ends or ctx does. Then it cancels what is still
// going and waits until the app under test has stopped.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, s.stop = context.WithCancel(ctx)
	defer s.stop()
	s.out, s.calls = out, map[string]*call{}

	lines := make(chan []byte)
	go func() {
		// The end of the input ends a run at once, even if we are busy with something else.
		defer s.stop()
		for r := bufio.NewReader(in); ; {
			line, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		select {
		case line := <-lines:
			s.handle(ctx, line)
		case <-ctx.Done():
			s.work.Wait()
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.err
		}
	}
}

func (s *Server) handle(ctx context.Context, line []byte) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		if !json.Valid(line) {
			s.fail(request{}, &rpcError{Code: codeParse, Message: "that line isn't valid JSON"})
			return
		}
		s.fail(request{id: usableID(m.ID)}, &rpcError{Code: codeRequest, Message: "each line has to be one JSON-RPC request or notification"})
		return
	}
	if m.Method == "" && (m.Result != nil || m.Error != nil) {
		return // an answer, though we never ask anything
	}
	var p params
	var bad error
	if m.Params != nil {
		bad = json.Unmarshal(m.Params, &p)
	}
	if m.ID == nil {
		// Notifications never get an answer, not even a complaint.
		if m.Method == "notifications/cancelled" && bad == nil {
			s.cancel(p.RequestID)
		}
		return
	}

	req := request{id: usableID(m.ID), stateful: p.Meta.Version == nil, params: p}
	switch {
	case req.id == nil:
		s.fail(req, &rpcError{Code: codeRequest, Message: "a request's id has to be a string or a number"})
		return
	case m.JSONRPC != "2.0" || m.Method == "":
		s.fail(req, &rpcError{Code: codeRequest, Message: `a request needs "jsonrpc": "2.0" and a method`})
		return
	case bad != nil:
		s.fail(req, &rpcError{Code: codeParams, Message: "bad params: " + bad.Error()})
		return
	}
	if err := s.checkVersion(req, m.Method); err != nil {
		s.fail(req, err)
		return
	}

	switch {
	case m.Method == "tools/list":
		s.succeed(req, cacheable(req, map[string]any{"tools": tools}))
	case m.Method == "tools/call":
		s.call(ctx, req)
	case m.Method == "server/discover" && !req.stateful:
		s.succeed(req, cacheable(req, map[string]any{
			"supportedVersions": []string{current}, "capabilities": capabilities, "instructions": instructions,
		}))
	case m.Method == "initialize" && req.stateful:
		s.greeted = true
		version := p.ProtocolVersion
		if !slices.Contains(handshake, version) {
			version = handshake[0] // the client decides whether it can live with that
		}
		s.succeed(req, map[string]any{
			"protocolVersion": version, "capabilities": capabilities, "serverInfo": s.info(), "instructions": instructions,
		})
	case m.Method == "ping" && req.stateful:
		s.succeed(req, map[string]any{})
	default:
		s.fail(req, &rpcError{Code: codeMethod, Message: fmt.Sprintf("there is no method %q here", m.Method)})
	}
}

var capabilities = map[string]any{"tools": map[string]any{}}

func (s *Server) info() map[string]any {
	return map[string]any{"name": "prescale", "title": "PreScale", "version": s.Version}
}

// checkVersion makes sure we know which version a request uses, and speak it.
func (s *Server) checkVersion(req request, method string) *rpcError {
	meta := req.params.Meta
	switch {
	case !req.stateful && *meta.Version != current:
		return &rpcError{Code: codeBadVersion, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": []string{current}, "requested": *meta.Version}}
	case !req.stateful && meta.Capabilities == nil:
		return &rpcError{Code: codeParams, Message: "_meta needs " + metaClientsSide}
	case req.stateful && !s.greeted && method != "initialize" && method != "ping":
		return &rpcError{Code: codeParams, Message: fmt.Sprintf(
			"which protocol version is this? Send initialize first (%s), or put %s in _meta (%s)", strings.Join(handshake, " or "), metaVersion, current)}
	}
	return nil
}

// usableID returns id if it is a string or a number, and otherwise nil.
func usableID(id json.RawMessage) json.RawMessage {
	if len(id) > 0 && (id[0] == '"' || id[0] == '-' || id[0] >= '0' && id[0] <= '9') {
		return id
	}
	return nil
}

func cacheable(req request, result map[string]any) map[string]any {
	if !req.stateful {
		result["ttlMs"], result["cacheScope"] = toolListForMS, "public"
	}
	return result
}

func (s *Server) call(ctx context.Context, req request) {
	t := findTool(req.params.Name)
	if t == nil {
		s.fail(req, &rpcError{Code: codeParams, Message: "Unknown tool: " + req.params.Name})
		return
	}
	c := &call{request: req}
	c.ctx, c.cancel = context.WithCancel(ctx)
	s.mu.Lock()
	refused := t.runs && s.busy
	if !refused {
		s.busy = s.busy || t.runs
		s.calls[string(req.id)] = c
	}
	s.mu.Unlock()
	if refused {
		c.cancel()
		s.succeed(req, failure("another run is still going, and runs share the app's port", "wait for its result, then call this again"))
		return
	}
	// In the background, so that a ping or a cancellation gets through during a run.
	s.work.Go(func() {
		defer c.cancel()
		result := t.answer(s, c)
		s.mu.Lock()
		defer s.mu.Unlock()
		if t.runs {
			s.busy = false
		}
		if s.calls[string(req.id)] == c {
			delete(s.calls, string(req.id))
		}
		if !c.silent && result != nil {
			s.writeResult(req, result)
		}
	})
}

// cancel ends a tool call. After this, nothing more is sent about it.
func (s *Server) cancel(id json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.calls[string(id)]; c != nil {
		c.silent = true
		c.cancel()
	}
}

// progress tells the client what a call is doing, if it asked for that.
func (s *Server) progress(c *call, text string) {
	token := usableID(c.params.Meta.ProgressToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	if token == nil || c.silent {
		return
	}
	c.steps++
	s.write(map[string]any{
		"jsonrpc": "2.0", "method": "notifications/progress",
		"params": map[string]any{"progressToken": token, "progress": c.steps, "message": strings.TrimSpace(text)},
	})
}

func (s *Server) succeed(req request, result map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeResult(req, result)
}

func (s *Server) writeResult(req request, result map[string]any) {
	if !req.stateful {
		result["resultType"] = "complete"
		result["_meta"] = map[string]any{metaServer: s.info()}
	}
	s.write(map[string]any{"jsonrpc": "2.0", "id": req.id, "result": result})
}

func (s *Server) fail(req request, e *rpcError) {
	m := map[string]any{"jsonrpc": "2.0", "error": e}
	if req.id != nil {
		m["id"] = req.id
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write(m)
}

// write sends one message. The caller holds s.mu.
func (s *Server) write(m map[string]any) {
	line, err := marshal(m)
	if err == nil {
		_, err = s.out.Write(append(line, '\n'))
	}
	if err != nil {
		// Nobody is listening, so there is no point in going on with a run.
		s.err = errors.Join(s.err, fmt.Errorf("can't answer the client: %w", err))
		s.stop()
	}
}

// marshal writes JSON on one line and leaves <, > and & readable.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}
