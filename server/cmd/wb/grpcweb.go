package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// webConn is a gRPC client connection that speaks gRPC-Web over plain HTTP.
//
// It exists because the public path to Workbench is HTTP/1.1 end to end: the
// Google load balancer talks HTTP/1.1 to nginx, and nginx proxies /api/ to
// the server with proxy_http_version 1.1 (ADR 0005). Native gRPC needs
// HTTP/2 trailers and cannot cross that path; gRPC-Web, which moves the
// trailers into the body, is what the web app already uses there. kagent's
// server answers both on one port, so a generated client works unchanged
// over either transport.
//
// Unary and server-streaming calls are supported; gRPC-Web has no client or
// bidirectional streaming, and no Workbench or A2A method a client uses needs it.
type webConn struct {
	base   string // e.g. https://workbench.example.com/api
	client *http.Client
	// header adds per-call headers (the bearer token).
	header func(context.Context, http.Header) error
}

var _ grpc.ClientConnInterface = (*webConn)(nil)

// Invoke implements grpc.ClientConnInterface.
func (c *webConn) Invoke(ctx context.Context, method string, args, reply any, _ ...grpc.CallOption) error {
	s := &webStream{conn: c, ctx: ctx, method: method}
	if err := s.SendMsg(args); err != nil {
		return err
	}
	if err := s.CloseSend(); err != nil {
		return err
	}
	defer s.close()
	if err := s.RecvMsg(reply); err != nil {
		if err == io.EOF {
			return status.Error(codes.Internal, "gRPC-Web: no response message")
		}
		return err
	}
	// Drain to the trailers: a unary call fails if its status says so.
	return s.recvEnd()
}

// NewStream implements grpc.ClientConnInterface for server streaming.
func (c *webConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
	if desc.ClientStreams {
		return nil, status.Error(codes.Unimplemented, "gRPC-Web cannot carry client streams; use --transport grpc")
	}
	return &webStream{conn: c, ctx: ctx, method: method}, nil
}

// webStream is one call. The request is sent on CloseSend, because a
// server-streaming call has exactly one request message.
type webStream struct {
	conn    *webConn
	ctx     context.Context
	method  string
	request []byte
	sent    bool

	resp    *http.Response
	body    *bufio.Reader
	header  metadata.MD
	trailer metadata.MD
	done    bool
	err     error
}

func (s *webStream) Header() (metadata.MD, error) { return s.header, nil }
func (s *webStream) Trailer() metadata.MD         { return s.trailer }
func (s *webStream) Context() context.Context     { return s.ctx }

func (s *webStream) SendMsg(m any) error {
	if s.request != nil {
		return status.Error(codes.Internal, "gRPC-Web: one request message per call")
	}
	pm, ok := m.(proto.Message)
	if !ok {
		return status.Errorf(codes.Internal, "gRPC-Web: %T is not a protobuf message", m)
	}
	b, err := proto.Marshal(pm)
	if err != nil {
		return status.Errorf(codes.Internal, "gRPC-Web: marshal: %v", err)
	}
	s.request = b
	return nil
}

func (s *webStream) CloseSend() error {
	if s.sent {
		return nil
	}
	s.sent = true
	frame := make([]byte, 5+len(s.request))
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(s.request)))
	copy(frame[5:], s.request)

	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, s.conn.base+s.method, bytes.NewReader(frame))
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	req.Header.Set("Content-Type", "application/grpc-web+proto")
	req.Header.Set("Accept", "application/grpc-web+proto")
	req.Header.Set("X-Grpc-Web", "1")
	req.Header.Set("X-User-Agent", "wb")
	if md, ok := metadata.FromOutgoingContext(s.ctx); ok {
		for k, vs := range md {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
	}
	if s.conn.header != nil {
		if err := s.conn.header(s.ctx, req.Header); err != nil {
			return err
		}
	}
	resp, err := s.conn.client.Do(req)
	if err != nil {
		if s.ctx.Err() != nil {
			return status.FromContextError(s.ctx.Err()).Err()
		}
		return status.Errorf(codes.Unavailable, "gRPC-Web: %v", err)
	}
	s.resp = resp
	s.header = headerMD(resp.Header)
	// A trailers-only answer (an error before any message) puts the status
	// in the headers.
	if st := resp.Header.Get("Grpc-Status"); st != "" {
		s.done = true
		s.trailer = s.header
		s.err = statusFrom(st, resp.Header.Get("Grpc-Message"))
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		s.done = true
		s.err = httpStatusError(resp)
		return nil
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/grpc-web") {
		s.done = true
		s.err = status.Errorf(codes.Unknown, "gRPC-Web: unexpected content type %q from %s (is --server the Workbench origin?)", ct, s.conn.base)
		return nil
	}
	s.body = bufio.NewReader(resp.Body)
	return nil
}

func (s *webStream) close() {
	if s.resp != nil {
		_ = s.resp.Body.Close()
	}
}

// RecvMsg reads the next message; io.EOF after a successful end of stream.
func (s *webStream) RecvMsg(m any) error {
	if !s.sent {
		if err := s.CloseSend(); err != nil {
			return err
		}
	}
	for {
		if s.done {
			s.close()
			if s.err != nil {
				return s.err
			}
			return io.EOF
		}
		flag, data, err := readFrame(s.body)
		if err != nil {
			s.done = true
			if err == io.EOF {
				s.err = status.Error(codes.Internal, "gRPC-Web: stream ended without a status")
			} else if s.ctx.Err() != nil {
				s.err = status.FromContextError(s.ctx.Err()).Err()
			} else {
				s.err = status.Errorf(codes.Unavailable, "gRPC-Web: %v", err)
			}
			continue
		}
		if flag&0x80 != 0 {
			s.done = true
			s.trailer = parseTrailer(data)
			s.err = statusFrom(first(s.trailer, "grpc-status"), first(s.trailer, "grpc-message"))
			continue
		}
		if flag&0x01 != 0 {
			s.done = true
			s.err = status.Error(codes.Unimplemented, "gRPC-Web: compressed messages are not supported")
			continue
		}
		pm, ok := m.(proto.Message)
		if !ok {
			return status.Errorf(codes.Internal, "gRPC-Web: %T is not a protobuf message", m)
		}
		if err := proto.Unmarshal(data, pm); err != nil {
			return status.Errorf(codes.Internal, "gRPC-Web: unmarshal: %v", err)
		}
		return nil
	}
}

// recvEnd reads to the end of a unary call and returns its status.
func (s *webStream) recvEnd() error {
	for !s.done {
		flag, data, err := readFrame(s.body)
		if err != nil {
			return status.Errorf(codes.Internal, "gRPC-Web: stream ended without a status: %v", err)
		}
		if flag&0x80 != 0 {
			s.done = true
			s.trailer = parseTrailer(data)
			s.err = statusFrom(first(s.trailer, "grpc-status"), first(s.trailer, "grpc-message"))
		}
	}
	return s.err
}

// maxFrame bounds one message; Workbench's own limit is far below it.
const maxFrame = 64 << 20

func readFrame(r *bufio.Reader) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		if err == io.ErrUnexpectedEOF {
			return 0, nil, errors.New("truncated frame header")
		}
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes is too large", n)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, errors.New("truncated frame")
	}
	return head[0], data, nil
}

// parseTrailer reads the trailer frame: HTTP/1-style header lines.
func parseTrailer(b []byte) metadata.MD {
	md := metadata.MD{}
	for line := range strings.SplitSeq(string(b), "\r\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		md.Append(strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v))
	}
	return md
}

func headerMD(h http.Header) metadata.MD {
	md := metadata.MD{}
	for k, vs := range h {
		md.Append(strings.ToLower(k), vs...)
	}
	return md
}

func first(md metadata.MD, k string) string {
	if v := md.Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}

func statusFrom(code, msg string) error {
	n, err := strconv.Atoi(code)
	if err != nil {
		return status.Errorf(codes.Unknown, "gRPC-Web: bad grpc-status %q", code)
	}
	if n == 0 {
		return nil
	}
	if m, err := url.PathUnescape(msg); err == nil {
		msg = m
	}
	return status.Error(codes.Code(n), msg)
}

// httpStatusError maps an HTTP failure before gRPC (the load balancer, nginx,
// Cloud Armor or the waker answering) to a status a person can act on.
func httpStatusError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	text := strings.TrimSpace(string(body))
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/html") {
		text = ""
	}
	code := codes.Unknown
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		code = codes.Unauthenticated
	case http.StatusForbidden:
		code = codes.PermissionDenied
	case http.StatusNotFound:
		code = codes.Unimplemented
	case http.StatusTooManyRequests:
		code = codes.ResourceExhausted
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		code = codes.Unavailable
	}
	msg := "HTTP " + resp.Status
	if text != "" {
		msg += ": " + text
	}
	return status.Error(code, msg)
}
