package mcp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

const maxFrameBytes = 16 * 1024 * 1024 // 限制单帧最大 16 MiB，防止畸形 Content-Length 触发内存溢出

type frameMode int

const (
	frameNewline frameMode = iota // MCP Stdio 标准换行分隔 JSON-RPC 模式
	frameHeader                   // 兼容 LSP 风格的 Content-Length 头帧模式
)

// readFrame 自动识别换行分隔与 Content-Length 双帧格式，并剥离行首可能存在的 UTF-8 BOM。
func readFrame(br *bufio.Reader) ([]byte, frameMode, error) {
	for {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimSpace(strings.TrimPrefix(line, "\xef\xbb\xbf"))
		if trimmed == "" {
			if err != nil {
				return nil, frameNewline, err
			}
			continue
		}

		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "content-length:") || strings.HasPrefix(lower, "content-type:") {
			contentLen := -1
			if strings.HasPrefix(lower, "content-length:") {
				n, parseErr := parseContentLength(trimmed)
				if parseErr != nil {
					return nil, frameHeader, parseErr
				}
				contentLen = n
			}

			for {
				hdrLine, hdrErr := br.ReadString('\n')
				hdrTrimmed := strings.TrimSpace(hdrLine)
				if hdrTrimmed == "" {
					if hdrErr != nil && !errors.Is(hdrErr, io.EOF) {
						return nil, frameHeader, hdrErr
					}
					break
				}
				if strings.HasPrefix(strings.ToLower(hdrTrimmed), "content-length:") {
					n, parseErr := parseContentLength(hdrTrimmed)
					if parseErr != nil {
						return nil, frameHeader, parseErr
					}
					contentLen = n
				}
				if hdrErr != nil {
					return nil, frameHeader, io.ErrUnexpectedEOF
				}
			}

			if contentLen <= 0 {
				return nil, frameHeader, fmt.Errorf("缺少有效的 Content-Length 头: %d", contentLen)
			}
			body := make([]byte, contentLen)
			if _, readErr := io.ReadFull(br, body); readErr != nil {
				return nil, frameHeader, readErr
			}
			return body, frameHeader, nil
		}

		if err != nil && !errors.Is(err, io.EOF) {
			return nil, frameNewline, err
		}
		return []byte(trimmed), frameNewline, nil
	}
}

func parseContentLength(headerLine string) (int, error) {
	idx := strings.IndexByte(headerLine, ':')
	if idx < 0 {
		return 0, fmt.Errorf("无效头格式: %q", headerLine)
	}
	val := strings.TrimSpace(headerLine[idx+1:])
	n, err := strconv.Atoi(val)
	if err != nil || n <= 0 || n > maxFrameBytes {
		return 0, fmt.Errorf("无效或超限的 Content-Length 数值: %q", val)
	}
	return n, nil
}

func writeFrame(mu *sync.Mutex, bw *bufio.Writer, mode frameMode, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	mu.Lock()
	defer mu.Unlock()

	if mode == frameHeader {
		if _, err := fmt.Fprintf(bw, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
			return err
		}
		if _, err := bw.Write(data); err != nil {
			return err
		}
	} else {
		if _, err := bw.Write(data); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	return bw.Flush()
}
