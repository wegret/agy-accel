package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/version"
)

const (
	serverName             = "agy-accel"
	defaultProtocolVersion = "2025-03-26"
	toolCallTimeout        = 150 * time.Second
	rootsRequestTimeout    = 5 * time.Second
)

type rootsSync struct {
	done chan struct{}
	err  error
}

type pendingHandler func(msg rpcIncomingMessage, transportErr error)

type inboundFrame struct {
	payload []byte
	mode    frameMode
}

// frameQueue 提供非阻塞入队与有序出队，确保读协程在服务端等待 roots/list 响应期间不会阻塞于客户端流水线请求。
type frameQueue struct {
	mu     sync.Mutex
	items  []inboundFrame
	closed bool
	err    error
	notify chan struct{}
	done   chan struct{}
}

func newFrameQueue() *frameQueue {
	return &frameQueue{
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
}

func (q *frameQueue) push(f inboundFrame) {
	q.mu.Lock()
	q.items = append(q.items, f)
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *frameQueue) close(err error) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	q.err = err
	q.mu.Unlock()
	close(q.done)
}

func (q *frameQueue) pop(ctx context.Context) (inboundFrame, bool, error) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			f := q.items[0]
			q.items = q.items[1:]
			q.mu.Unlock()
			return f, true, nil
		}
		if q.closed {
			err := q.err
			q.mu.Unlock()
			return inboundFrame{}, false, err
		}
		q.mu.Unlock()

		select {
		case <-ctx.Done():
			return inboundFrame{}, false, ctx.Err()
		case <-q.notify:
		case <-q.done:
		}
	}
}

type Server struct {
	cfg         config.Config
	spillStore  *spill.Store
	configRoots []string // 来自可信配置（--root / AGY_ACCEL_ALLOWED_ROOTS / config.json）的授权根目录

	mu                  sync.RWMutex
	initRoots           []string // 兼容 initialize 阶段传入的 workspaceFolders / rootUri / rootPath
	hostRoots           []string // 标准 MCP roots/list 同步得到的宿主根目录
	clientSupportsRoots bool
	hostRootsSynced     bool
	rootsDirty          bool
	rootsGen            uint64
	activeSync          *rootsSync

	nextReqID      uint64
	pending        map[string]pendingHandler
	readerClosed   bool
	readerCloseErr error
}

func NewServer(cfg config.Config) *Server {
	return &Server{
		cfg:         cfg,
		spillStore:  spill.NewStore(cfg.DataDir, cfg.Spill),
		configRoots: normalizeRootPaths(cfg.Workspace.AllowedRoots, false),
		pending:     make(map[string]pendingHandler),
	}
}

// Serve 在指定流上运行双向 MCP JSON-RPC 2.0 主循环，支持单条/批量请求、双帧自动适配及标准 roots/list 协议。
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	s.readerClosed = false
	s.readerCloseErr = nil
	s.pending = make(map[string]pendingHandler)
	s.activeSync = nil
	s.mu.Unlock()
	defer s.cancelAllPending(io.EOF)

	br := bufio.NewReader(in)
	bw := bufio.NewWriter(out)
	var writeMu sync.Mutex
	queue := newFrameQueue()

	go func() {
		for {
			payload, mode, err := readFrame(br)
			if err != nil {
				if errors.Is(err, io.EOF) {
					s.cancelAllPending(io.EOF)
					queue.close(nil)
				} else {
					s.cancelAllPending(err)
					queue.close(err)
				}
				return
			}

			trimmed := bytes.TrimSpace(payload)
			if len(trimmed) == 0 {
				continue
			}

			if trimmed[0] == '[' {
				if remaining := s.extractBatchResponses(trimmed); len(remaining) > 0 {
					queue.push(inboundFrame{payload: remaining, mode: mode})
				}
				continue
			}

			if s.tryDeliverResponse(trimmed) {
				continue
			}
			queue.push(inboundFrame{payload: trimmed, mode: mode})
		}
	}()

	for {
		frame, ok, err := queue.pop(ctx)
		if !ok {
			return err
		}

		trimmed := frame.payload
		mode := frame.mode
		if trimmed[0] == '[' {
			var reqs []rpcRequest
			if err := json.Unmarshal(trimmed, &reqs); err != nil || len(reqs) == 0 {
				if wErr := writeFrame(&writeMu, bw, mode, errorResponse(json.RawMessage("null"), -32700, "无效的 JSON-RPC 批量请求")); wErr != nil {
					return wErr
				}
				continue
			}
			var batchResps []rpcResponse
			for _, req := range reqs {
				if resp, hasResp := s.handleRequest(ctx, req, &writeMu, bw, mode); hasResp {
					batchResps = append(batchResps, resp)
				}
			}
			if len(batchResps) > 0 {
				if wErr := writeFrame(&writeMu, bw, mode, batchResps); wErr != nil {
					return wErr
				}
			}
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			if wErr := writeFrame(&writeMu, bw, mode, errorResponse(json.RawMessage("null"), -32700, fmt.Sprintf("JSON 解析失败: %v", err))); wErr != nil {
				return wErr
			}
			continue
		}

		if resp, hasResp := s.handleRequest(ctx, req, &writeMu, bw, mode); hasResp {
			if wErr := writeFrame(&writeMu, bw, mode, resp); wErr != nil {
				return wErr
			}
		}
	}
}

func (s *Server) handleRequest(
	ctx context.Context,
	req rpcRequest,
	writeMu *sync.Mutex,
	bw *bufio.Writer,
	mode frameMode,
) (rpcResponse, bool) {
	trimmedID := bytes.TrimSpace(req.ID)
	if len(trimmedID) == 0 || bytes.Equal(trimmedID, []byte("null")) {
		s.handleNotification(req.Method, writeMu, bw, mode)
		return rpcResponse{}, false
	}

	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return errorResponse(trimmedID, -32600, "不支持的 jsonrpc 版本"), true
	}
	if strings.TrimSpace(req.Method) == "" {
		return errorResponse(trimmedID, -32600, "缺少 method 字段"), true
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(trimmedID, req.Params), true
	case "ping":
		return successResponse(trimmedID, map[string]any{}), true
	case "tools/list":
		return successResponse(trimmedID, map[string]any{"tools": toolDefinitions()}), true
	case "tools/call":
		return s.handleToolsCall(ctx, trimmedID, req.Params, writeMu, bw, mode), true
	default:
		return errorResponse(trimmedID, -32601, fmt.Sprintf("未知方法: %s", req.Method)), true
	}
}

func (s *Server) handleNotification(method string, writeMu *sync.Mutex, bw *bufio.Writer, mode frameMode) {
	switch strings.TrimSpace(method) {
	case "notifications/initialized":
		s.mu.RLock()
		supports := s.clientSupportsRoots
		s.mu.RUnlock()
		if supports {
			_ = s.startRootsRefresh(writeMu, bw, mode)
		}
	case "notifications/roots/list_changed":
		s.mu.Lock()
		supports := s.clientSupportsRoots
		if supports {
			s.rootsDirty = true
		}
		s.mu.Unlock()
		if supports {
			_ = s.startRootsRefresh(writeMu, bw, mode)
		}
	}
}

func (s *Server) handleInitialize(id, rawParams json.RawMessage) rpcResponse {
	var params initializeParams
	if trimmed := bytes.TrimSpace(rawParams); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &params); err != nil {
			return errorResponse(id, -32602, fmt.Sprintf("initialize 参数无效: %v", err))
		}
	}

	protoVer := strings.TrimSpace(params.ProtocolVersion)
	if protoVer == "" {
		protoVer = defaultProtocolVersion
	}

	var rawInitRoots []string
	for _, wf := range params.WorkspaceFolders {
		if wf.URI != "" {
			rawInitRoots = append(rawInitRoots, wf.URI)
		} else if wf.Path != "" {
			rawInitRoots = append(rawInitRoots, wf.Path)
		}
	}
	if len(rawInitRoots) == 0 {
		if params.RootURI != "" {
			rawInitRoots = append(rawInitRoots, params.RootURI)
		}
		if params.RootPath != "" {
			rawInitRoots = append(rawInitRoots, params.RootPath)
		}
	}
	initRoots := normalizeRootPaths(rawInitRoots, false)
	supportsRoots := params.Capabilities != nil && params.Capabilities.Roots != nil

	s.mu.Lock()
	s.initRoots = initRoots
	s.clientSupportsRoots = supportsRoots
	if supportsRoots {
		s.hostRoots = nil
		s.hostRootsSynced = false
		s.rootsDirty = true
		s.activeSync = nil
	}
	s.mu.Unlock()

	return successResponse(id, map[string]any{
		"protocolVersion": protoVer,
		"capabilities": map[string]any{
			"tools": map[string]any{},
		},
		"serverInfo": map[string]any{
			"name":    serverName,
			"version": version.Version,
		},
	})
}

func (s *Server) handleToolsCall(
	ctx context.Context,
	id, rawParams json.RawMessage,
	writeMu *sync.Mutex,
	bw *bufio.Writer,
	mode frameMode,
) rpcResponse {
	var params callToolParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return errorResponse(id, -32602, fmt.Sprintf("tools/call 参数无效: %v", err))
	}
	name := strings.TrimSpace(params.Name)
	if name == "" {
		return errorResponse(id, -32602, "tools/call 缺少工具名 name")
	}
	if !isKnownTool(name) {
		return errorResponse(id, -32602, fmt.Sprintf("未知工具: %s", name))
	}

	callCtx, cancel := context.WithTimeout(ctx, toolCallTimeout)
	defer cancel()

	rootsErr := s.ensureRootsSynced(callCtx, writeMu, bw, mode)
	roots := s.authorizedRoots()
	if len(roots) == 0 {
		if rootsErr != nil {
			return successResponse(id, callToolResult{
				Content: []textContent{{Type: "text", Text: fmt.Sprintf("同步宿主 roots/list 失败: %v", rootsErr)}},
				IsError: true,
			})
		}
		// 宿主显式声明支持 MCP roots 且返回空列表时保持 fail-closed，不退回信任请求自选 cwd。
		if s.hostEnforcesRoots() {
			return successResponse(id, callToolResult{
				Content: []textContent{{Type: "text", Text: "拒绝执行：宿主未提供任何授权工作区根目录（roots/list 为空）"}},
				IsError: true,
			})
		}
	}

	output, err := ExecuteTool(callCtx, s.cfg, s.spillStore, name, params.Arguments, roots, true)
	if err != nil {
		text := output
		if strings.TrimSpace(text) == "" {
			text = err.Error()
		} else if !strings.Contains(text, err.Error()) {
			text = text + "\n" + err.Error()
		}
		return successResponse(id, callToolResult{
			Content: []textContent{{Type: "text", Text: text}},
			IsError: true,
		})
	}
	return successResponse(id, callToolResult{
		Content: []textContent{{Type: "text", Text: output}},
		IsError: false,
	})
}

func (s *Server) startRootsRefresh(writeMu *sync.Mutex, bw *bufio.Writer, mode frameMode) *rootsSync {
	syncObj := &rootsSync{done: make(chan struct{})}

	s.mu.Lock()
	s.rootsGen++
	gen := s.rootsGen
	s.nextReqID++
	reqID := fmt.Sprintf("agy-roots-%d", s.nextReqID)
	s.activeSync = syncObj
	readerClosed := s.readerClosed
	closeErr := s.readerCloseErr

	var finishOnce sync.Once
	finish := func(parsed []string, resErr error) {
		finishOnce.Do(func() {
			s.mu.Lock()
			if gen == s.rootsGen {
				if resErr == nil {
					s.hostRoots = parsed
					s.hostRootsSynced = true
					s.rootsDirty = false
				} else {
					s.hostRoots = nil
					s.hostRootsSynced = false
					s.rootsDirty = true
				}
				if s.activeSync == syncObj {
					s.activeSync = nil
				}
			}
			s.mu.Unlock()
			syncObj.err = resErr
			close(syncObj.done)
		})
	}

	if !readerClosed {
		s.pending[reqID] = func(msg rpcIncomingMessage, transportErr error) {
			switch {
			case transportErr != nil:
				finish(nil, transportErr)
			case msg.Error != nil:
				finish(nil, fmt.Errorf("宿主返回错误 (%d): %s", msg.Error.Code, msg.Error.Message))
			default:
				var res rootsListResult
				if err := json.Unmarshal(msg.Result, &res); err != nil {
					finish(nil, fmt.Errorf("解析 roots/list 响应失败: %w", err))
					return
				}
				uris := make([]string, 0, len(res.Roots))
				for _, r := range res.Roots {
					if r.URI != "" {
						uris = append(uris, r.URI)
					}
				}
				finish(normalizeRootPaths(uris, true), nil)
			}
		}
	}
	s.mu.Unlock()

	req := rpcOutgoingRequest{
		JSONRPC: "2.0",
		ID:      reqID,
		Method:  "roots/list",
	}
	writeErr := writeFrame(writeMu, bw, mode, req)
	if writeErr != nil || readerClosed {
		err := writeErr
		if err == nil {
			err = closeErr
			if err == nil {
				err = io.EOF
			}
		}
		s.mu.Lock()
		delete(s.pending, reqID)
		s.mu.Unlock()
		finish(nil, err)
	}
	return syncObj
}

func (s *Server) ensureRootsSynced(ctx context.Context, writeMu *sync.Mutex, bw *bufio.Writer, mode frameMode) error {
	s.mu.RLock()
	supports := s.clientSupportsRoots
	active := s.activeSync
	needRefresh := s.rootsDirty || !s.hostRootsSynced
	s.mu.RUnlock()

	if !supports {
		return nil
	}
	if active == nil && needRefresh {
		active = s.startRootsRefresh(writeMu, bw, mode)
	}
	if active == nil {
		return nil
	}

	timer := time.NewTimer(rootsRequestTimeout)
	defer timer.Stop()

	select {
	case <-active.done:
		return active.err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("等待宿主响应 roots/list 超时")
	}
}

func (s *Server) tryDeliverResponse(raw []byte) bool {
	var msg rpcIncomingMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return false
	}
	return s.deliverIfResponse(msg)
}

func (s *Server) extractBatchResponses(raw []byte) []byte {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return raw
	}
	var remaining []json.RawMessage
	for _, item := range items {
		var msg rpcIncomingMessage
		if err := json.Unmarshal(item, &msg); err == nil && s.deliverIfResponse(msg) {
			continue
		}
		remaining = append(remaining, item)
	}
	if len(remaining) == 0 {
		return nil
	}
	out, err := json.Marshal(remaining)
	if err != nil {
		return raw
	}
	return out
}

func (s *Server) deliverIfResponse(msg rpcIncomingMessage) bool {
	if strings.TrimSpace(msg.Method) != "" {
		return false
	}
	idKey, ok := decodeResponseID(msg.ID)
	if !ok {
		return false
	}
	if len(bytes.TrimSpace(msg.Result)) == 0 && msg.Error == nil {
		return false
	}

	s.mu.Lock()
	handler := s.pending[idKey]
	delete(s.pending, idKey)
	s.mu.Unlock()

	if handler != nil {
		handler(msg, nil)
	}
	return true
}

func (s *Server) cancelAllPending(err error) {
	s.mu.Lock()
	s.readerClosed = true
	s.readerCloseErr = err
	handlers := make([]pendingHandler, 0, len(s.pending))
	for id, h := range s.pending {
		handlers = append(handlers, h)
		delete(s.pending, id)
	}
	s.mu.Unlock()

	for _, h := range handlers {
		h(rpcIncomingMessage{}, err)
	}
}

func decodeResponseID(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	var strID string
	if err := json.Unmarshal(trimmed, &strID); err == nil {
		return strID, true
	}
	return string(trimmed), true
}

func (s *Server) hostEnforcesRoots() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.clientSupportsRoots
}

// authorizedRoots 按优先级返回当前会话受信任的根目录：标准 roots/list > 旧式 initialize 根目录 > 可信配置根目录。
func (s *Server) authorizedRoots() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var src []string
	switch {
	case s.clientSupportsRoots:
		if s.hostRootsSynced && len(s.hostRoots) > 0 {
			src = s.hostRoots
		} else if len(s.configRoots) > 0 {
			src = s.configRoots
		}
	case len(s.initRoots) > 0:
		src = s.initRoots
	case len(s.configRoots) > 0:
		src = s.configRoots
	}

	if len(src) == 0 {
		return nil
	}
	cp := make([]string, len(src))
	copy(cp, src)
	return cp
}

func normalizeRootPaths(raws []string, strictFileURI bool) []string {
	var out []string
	seen := make(map[string]bool, len(raws))
	for _, raw := range raws {
		var p string
		if strictFileURI {
			p = parseFileURIOnly(raw)
		} else {
			p = ParseFileURI(raw)
		}
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out
}
