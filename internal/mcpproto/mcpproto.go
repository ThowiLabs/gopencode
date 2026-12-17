// Package mcpproto is the shared MCP wire vocabulary: the
// JSON-RPC 2.0 message shape and the legacy MCP types both sides
// of gopencode speak — the MCP client in internal/tui (tools from
// configured servers) and the MCP server module
// (internal/modules/mcpserver). One definition, so the client and
// the server can never drift apart on the wire.
//
// The dialect is the legacy initialize-based one every current
// MCP client speaks: protocol revisions 2025-03-26, 2025-06-18
// and 2025-11-25, negotiated in initialize.
package mcpproto

import (
	"encoding/json"
	"fmt"
)

// Supported protocol revisions, newest first. Negotiation: a
// client asking for one of these gets it; anything else gets the
// newest supported revision, per the MCP lifecycle spec (the
// client then decides whether it can continue).
var SupportedVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// LatestVersion is the newest revision gopencode speaks, and the
// one its own client offers in initialize.
const LatestVersion = "2025-11-25"

// NegotiateVersion answers an initialize protocolVersion: the
// requested revision when supported, else the latest supported.
func NegotiateVersion(requested string) string {
	for _, v := range SupportedVersions {
		if v == requested {
			return v
		}
	}
	return LatestVersion
}

// Message is one JSON-RPC 2.0 message on the wire. Requests carry
// id+method, responses carry id+result/error, notifications carry
// method without id.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC error object.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("MCP error %d: %s", e.Code, e.Message) }

// Standard JSON-RPC error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// ResultMessage builds a success response for id.
func ResultMessage(id json.RawMessage, result any) Message {
	raw, err := json.Marshal(result)
	if err != nil {
		return ErrorMessage(id, CodeInternalError, err.Error())
	}
	return Message{JSONRPC: "2.0", ID: id, Result: raw}
}

// ErrorMessage builds an error response for id.
func ErrorMessage(id json.RawMessage, code int, message string) Message {
	return Message{JSONRPC: "2.0", ID: id, Error: &Error{Code: code, Message: message}}
}

// Notification builds a server-to-client notification.
func Notification(method string, params any) Message {
	msg := Message{JSONRPC: "2.0", Method: method}
	if params != nil {
		if raw, err := json.Marshal(params); err == nil {
			msg.Params = raw
		}
	}
	return msg
}

// Implementation is a clientInfo/serverInfo block.
type Implementation struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Title   string `json:"title,omitempty"`
}

// InitializeParams is the initialize request's params.
type InitializeParams struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities,omitempty"`
	ClientInfo      Implementation `json:"clientInfo"`
}

// InitializeResult is the initialize response.
type InitializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      Implementation `json:"serverInfo"`
	Instructions    string         `json:"instructions,omitempty"`
}

// ToolAnnotations are the MCP tool hints clients use to decide
// how much confirmation a call needs.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint,omitempty"`
	DestructiveHint bool   `json:"destructiveHint,omitempty"`
	IdempotentHint  bool   `json:"idempotentHint,omitempty"`
	OpenWorldHint   bool   `json:"openWorldHint,omitempty"`
}

// Tool is one entry of tools/list. Server tags a client-side tool
// with the server it came from; it is never on the wire.
type Tool struct {
	Server      string           `json:"-"`
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// ToolsListResult is the tools/list response.
type ToolsListResult struct {
	Tools []Tool `json:"tools"`
}

// CallToolParams is the tools/call request's params. Meta carries
// the progressToken a client sends when it wants progress
// notifications on the same response stream.
type CallToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Meta      *RequestMeta    `json:"_meta,omitempty"`
}

// RequestMeta is the _meta block of a request.
type RequestMeta struct {
	ProgressToken json.RawMessage `json:"progressToken,omitempty"`
}

// ProgressParams is a notifications/progress payload.
type ProgressParams struct {
	ProgressToken json.RawMessage `json:"progressToken"`
	Progress      float64         `json:"progress"`
	Total         float64         `json:"total,omitempty"`
	Message       string          `json:"message,omitempty"`
}

// ContentPart is one part of a tool result.
type ContentPart struct {
	Type     string `json:"type"` // "text" | "image" | "resource" | ...
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// ToolResult is the result of tools/call: content parts, an
// optional structured form of the same answer, and the isError
// flag (a tool-level failure the model should see and react to,
// as opposed to a protocol error).
type ToolResult struct {
	Content           []ContentPart   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// TextResult builds a tool result whose single text part is the
// JSON encoding of value, with the same value as structured
// content: clients that read either form see the same answer.
func TextResult(value any) ToolResult {
	raw, err := json.Marshal(value)
	if err != nil {
		return ErrorResult(err.Error())
	}
	return ToolResult{
		Content:           []ContentPart{{Type: "text", Text: string(raw)}},
		StructuredContent: raw,
	}
}

// ErrorResult builds a tool-level error result.
func ErrorResult(message string) ToolResult {
	return ToolResult{
		Content: []ContentPart{{Type: "text", Text: message}},
		IsError: true,
	}
}
