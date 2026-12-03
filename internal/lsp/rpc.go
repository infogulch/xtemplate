package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

const (
	maxRPCMessageBytes = 32 << 20 // 32 MiB sanity cap
	maxRPCHeaders      = 64
	maxRPCHeaderLine   = 8 << 10 // 8 KiB per header line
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

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const (
	errCodeParseError     = -32700
	errCodeInvalidRequest = -32600
	errCodeMethodNotFound = -32601
	errCodeInvalidParams  = -32602
	errCodeInternalError  = -32603
)

type rpcConn struct {
	r  *bufio.Reader
	w  io.Writer
	mu sync.Mutex
}

func newRPCConn(r io.Reader, w io.Writer) *rpcConn {
	return &rpcConn{
		r: bufio.NewReader(r),
		w: w,
	}
}

func (c *rpcConn) readMessage() ([]byte, error) {
	contentLength := -1
	for headers := 0; ; headers++ {
		if headers > maxRPCHeaders {
			return nil, fmt.Errorf("too many RPC headers")
		}
		line, err := readBoundedLine(c.r, maxRPCHeaderLine)
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n < 0 || n > maxRPCMessageBytes {
				return nil, fmt.Errorf("invalid Content-Length: %q", v)
			}
			contentLength = n
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(c.r, body); err != nil {
		return nil, err
	}
	return body, nil
}

func readBoundedLine(r *bufio.Reader, maxLen int) (string, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", err
		}
		if len(buf)+len(chunk) > maxLen {
			return "", fmt.Errorf("RPC header line exceeds %d bytes", maxLen)
		}
		buf = append(buf, chunk...)
		if !isPrefix {
			return string(buf), nil
		}
	}
}

func (c *rpcConn) writeMessage(msg any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Content-Length: %d\r\n\r\n", len(body))
	buf.Write(body)

	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.w.Write(buf.Bytes())
	return err
}

func (c *rpcConn) reply(id json.RawMessage, result any) error {
	return c.writeMessage(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
}

func (c *rpcConn) replyError(id json.RawMessage, code int, msg string) error {
	return c.writeMessage(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: msg},
	})
}

func (c *rpcConn) notify(method string, params any) error {
	return c.writeMessage(rpcNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}
