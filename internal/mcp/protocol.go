package mcp

import (
	"bytes"
	"encoding/json"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcOutgoingRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcIncomingMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type clientCapabilities struct {
	Roots *rootsCapability `json:"roots,omitempty"`
}

type rootsCapability struct {
	ListChanged bool `json:"listChanged,omitempty"`
}

type initializeParams struct {
	ProtocolVersion  string              `json:"protocolVersion"`
	Capabilities     *clientCapabilities `json:"capabilities,omitempty"`
	RootURI          string              `json:"rootUri"`
	RootPath         string              `json:"rootPath"`
	WorkspaceFolders []struct {
		URI  string `json:"uri"`
		Path string `json:"path"`
		Name string `json:"name"`
	} `json:"workspaceFolders"`
}

type rootsListResult struct {
	Roots []struct {
		URI  string `json:"uri"`
		Name string `json:"name,omitempty"`
	} `json:"roots"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type callToolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// 仅对明确声明为数组的字段做字符串化 JSON 数组自动展开，避免误改 pattern/target/create 等代码正文。
var targetArrayFields = map[string]bool{
	"queries":  true,
	"files":    true,
	"symbols":  true,
	"ranges":   true,
	"edits":    true,
	"hunks":    true,
	"commands": true,
}

// NormalizeToolArgs 兼容部分宿主将数组参数二次序列化为 JSON 字符串的情况，并将空/null 归一化为 {}。
func NormalizeToolArgs(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}"), nil
	}

	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return trimmed, nil
	}
	if root == nil {
		return json.RawMessage("{}"), nil
	}

	normalizeObject(root)
	normalized, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(normalized), nil
}

func normalizeObject(obj map[string]any) {
	for key, val := range obj {
		if targetArrayFields[key] {
			if s, ok := val.(string); ok {
				if expanded, okExpanded := tryExpandJSONArray(s); okExpanded {
					val = expanded
					obj[key] = expanded
				}
			}
		}
		switch typed := val.(type) {
		case map[string]any:
			normalizeObject(typed)
		case []any:
			normalizeSlice(typed)
		}
	}
}

func normalizeSlice(items []any) {
	for _, item := range items {
		switch typed := item.(type) {
		case map[string]any:
			normalizeObject(typed)
		case []any:
			normalizeSlice(typed)
		}
	}
}

func tryExpandJSONArray(raw string) ([]any, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	var arr []any
	if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
		return nil, false
	}
	return arr, true
}

// ParseFileURI 将 file:// URI（含 Windows 盘符前缀与 UNC 路径）或普通本地路径转为文件路径，拒绝非 file:// 协议 URI。
func ParseFileURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		if strings.Contains(trimmed, "://") {
			return ""
		}
		return filepath.Clean(trimmed)
	}
	return parseFileURIOnly(trimmed)
}

// parseFileURIOnly 严格仅解析 MCP roots/list 规范要求的 file:// URI。
func parseFileURIOnly(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		return ""
	}

	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return ""
	}
	p := u.Path
	if p == "" && u.Opaque != "" {
		if unescaped, unescErr := url.PathUnescape(u.Opaque); unescErr == nil {
			p = unescaped
		} else {
			p = u.Opaque
		}
	}

	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		if runtime.GOOS == "windows" {
			return filepath.Clean(`\\` + u.Host + filepath.FromSlash(p))
		}
		return filepath.Clean("/" + u.Host + p)
	}
	// 兼容 file:///D:/work/... 形式：剥离盘符前多余的根斜杠。
	if len(p) >= 3 && p[0] == '/' && isASCIILetter(p[1]) && p[2] == ':' {
		p = p[1:]
	}
	if p == "" {
		return ""
	}
	return filepath.Clean(filepath.FromSlash(p))
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func successResponse(id json.RawMessage, result any) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func errorResponse(id json.RawMessage, code int, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}
