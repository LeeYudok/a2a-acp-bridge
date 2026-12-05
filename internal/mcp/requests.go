package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/jsonrpc"
)

type requestHandler func(context.Context, jsonrpc.Request) map[string]any

type requestStream struct {
	handle   requestHandler
	writer   *responseWriter
	requests requestSet
	workers  sync.WaitGroup
	prefix   string
	started  bool // only the input reader accesses the handshake state
}

type requestSet struct {
	mu sync.Mutex
	// A nil cancel function remembers a completed ID, which MCP clients cannot reuse.
	calls map[string]context.CancelFunc
}

func (s *requestSet) add(id string, cancel context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.calls[id]; seen {
		return false
	}
	s.calls[id] = cancel
	return true
}

func (s *requestSet) cancel(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.calls[id]; cancel != nil {
		cancel()
	}
}

func (s *requestSet) finish(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[id] = nil
}

type responseWriter struct {
	mu     sync.Mutex
	out    io.Writer
	cancel context.CancelFunc
	err    error
}

func (w *responseWriter) write(ctx context.Context, response map[string]any) {
	if response == nil {
		return
	}
	data, err := json.Marshal(response)
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil || w.err != nil {
		return
	}
	if _, err := w.out.Write(append(data, '\n')); err != nil {
		w.err = fmt.Errorf("MCP stdout 쓰기 실패: %w", err)
		w.cancel()
	}
}

type requestAuth func(context.Context) (context.Context, error)

func serveRequests(ctx context.Context, in io.Reader, out io.Writer, handle requestHandler) error {
	return serveRequestsWithAuth(ctx, in, out, nil, handle)
}

func serveRequestsWithAuth(ctx context.Context, in io.Reader, out io.Writer, auth requestAuth, handle requestHandler) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if reader, ok := in.(io.ReadCloser); ok {
		stopClosing := context.AfterFunc(ctx, func() { _ = reader.Close() })
		defer stopClosing()
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fmt.Errorf("MCP 세션 요청 키 생성 실패: %w", err)
	}
	stream := requestStream{
		handle:   handle,
		writer:   &responseWriter{out: out, cancel: cancel},
		requests: requestSet{calls: make(map[string]context.CancelFunc)},
		prefix:   hex.EncodeToString(nonce[:]) + ":",
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var authErr error
	for ctx.Err() == nil && scanner.Scan() {
		var req jsonrpc.Request
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.UseNumber()
		if decoder.Decode(&req) == nil {
			reqCtx := ctx
			if auth != nil {
				var err error
				reqCtx, err = auth(ctx)
				if err != nil {
					authErr = err
					cancel()
					break
				}
			}
			stream.dispatch(reqCtx, req)
		}
	}
	if scanner.Err() != nil {
		cancel()
	}
	stream.workers.Wait()
	if authErr != nil {
		return authErr
	}
	if stream.writer.err != nil {
		return stream.writer.err
	}
	return scanner.Err()
}

func (s *requestStream) dispatch(ctx context.Context, req jsonrpc.Request) {
	if req.Method == "notifications/cancelled" {
		s.requests.cancel(requestID(req.Params["requestId"]))
		return
	}
	id := requestID(req.ID)
	if id == "" {
		return
	}
	if req.Method != "tools/call" {
		s.handleInline(ctx, req, id)
		return
	}
	s.started = true
	ctx, stop := context.WithCancel(ctx)
	if !s.requests.add(id, stop) {
		stop()
		return
	}
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		defer s.requests.finish(id)
		defer stop()
		if ctx.Err() == nil {
			toolCtx := board.WithMessageRequestKey(ctx, s.prefix+id)
			s.writer.write(toolCtx, s.handle(toolCtx, req))
		}
	}()
}

func (s *requestStream) handleInline(ctx context.Context, req jsonrpc.Request, id string) {
	if !s.requests.add(id, nil) {
		return
	}
	if req.Method == "initialize" {
		if s.started {
			s.writer.write(ctx, map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]any{"code": -32600, "message": "MCP session already started"},
			})
			return
		}
		// Client identity is set before any tool goroutine can read it.
		s.started = true
	}
	s.writer.write(ctx, s.handle(ctx, req))
}

func requestID(id any) string {
	switch value := id.(type) {
	case string:
		return "s:" + value
	case json.Number:
		return integerRequestID(value.String())
	default:
		return ""
	}
}

// integerRequestID compares decoded JSON numbers exactly without expanding their exponent.
func integerRequestID(raw string) string {
	mantissa, exponent, _ := strings.Cut(strings.ReplaceAll(raw, "E", "e"), "e")
	sign := ""
	if strings.HasPrefix(mantissa, "-") {
		sign, mantissa = "-", mantissa[1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "n:0"
	}
	coefficient := strings.TrimRight(digits, "0")
	shift := int64(len(digits) - len(coefficient) - len(fraction))
	power, ok := integerPower(exponent, shift)
	if !ok {
		return ""
	}
	return "n:" + sign + coefficient + "e" + power
}

func integerPower(exponent string, shift int64) (string, bool) {
	negative := strings.HasPrefix(exponent, "-")
	digits := strings.TrimLeft(exponent, "+-0")
	if digits == "" {
		return strconv.FormatInt(shift, 10), shift >= 0
	}
	if len(digits) <= 18 {
		// JSON decoding has already validated the number. Eighteen digits leave
		// enough headroom to add the shift from an MCP line of at most 4 MiB.
		value, _ := strconv.ParseInt(digits, 10, 64)
		if negative {
			value = -value
		}
		value += shift
		return strconv.FormatInt(value, 10), value >= 0
	}
	if negative {
		return "", false
	}
	return shiftLargeExponent(digits, shift), true
}

// shiftLargeExponent adjusts the exponent's decimal digits without materializing
// the integer value or using arithmetic proportional to the exponent itself.
func shiftLargeExponent(digits string, shift int64) string {
	adjusted := []byte("0" + digits)
	for i := len(adjusted) - 1; i >= 0 && shift != 0; i-- {
		sum := int64(adjusted[i]-'0') + shift%10
		shift /= 10
		switch {
		case sum < 0:
			sum += 10
			shift--
		case sum >= 10:
			sum -= 10
			shift++
		}
		adjusted[i] = byte('0' + sum)
	}
	return strings.TrimLeft(string(adjusted), "0")
}
