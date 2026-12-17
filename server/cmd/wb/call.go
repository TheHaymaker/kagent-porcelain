package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

// defaultPackage is assumed for a bare Service/Method.
const defaultPackage = "workbench.v1"

// call invokes any method compiled into the binary, by name, with a JSON
// request. Every file of server/gen/workbench/v1 registers itself when the
// package is linked, so a service added there (crews, bots, work, lessons,
// library) is callable on the next build with no change here.
func (a *app) call(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("wb call", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.StringVar(&a.server, "server", a.server, "Workbench origin")
	fs.StringVar(&a.transport, "transport", a.transport, "grpc-web or grpc")
	body := fs.String("json", "{}", "request as JSON (protojson field names), or - to read stdin")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return a.listMethods()
	}
	if len(pos) != 1 {
		return errors.New("usage: wb call Service/Method [--json '{...}']")
	}
	md, fullMethod, err := findMethod(pos[0])
	if err != nil {
		return err
	}
	if md.IsStreamingClient() {
		return fmt.Errorf("%s takes a client stream, which wb does not send", fullMethod)
	}
	raw := *body
	if raw == "-" {
		b, err := io.ReadAll(a.stdin)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	in := newMessage(md.Input())
	if strings.TrimSpace(raw) != "" {
		if err := protojson.Unmarshal([]byte(raw), in); err != nil {
			return fmt.Errorf("request for %s: %w", fullMethod, err)
		}
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	if !md.IsStreamingServer() {
		out := newMessage(md.Output())
		if err := c.Invoke(ctx, fullMethod, in, out); err != nil {
			return err
		}
		return a.printJSON(out)
	}
	stream, err := c.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, fullMethod)
	if err != nil {
		return err
	}
	if err := stream.SendMsg(in); err != nil {
		return err
	}
	if err := stream.CloseSend(); err != nil {
		return err
	}
	for {
		out := newMessage(md.Output())
		if err := stream.RecvMsg(out); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		b, err := marshalJSON(out, false)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, string(b))
	}
}

// findMethod resolves "ApprovalService/ListInbox",
// "workbench.v1.ApprovalService/ListInbox" or the wire form with a leading slash.
func findMethod(name string) (protoreflect.MethodDescriptor, string, error) {
	name = strings.TrimPrefix(name, "/")
	svc, method, ok := strings.Cut(name, "/")
	if !ok {
		svc, method, ok = cutLast(name, ".")
		if !ok {
			return nil, "", fmt.Errorf("%q is not Service/Method", name)
		}
	}
	if !strings.Contains(svc, ".") {
		svc = defaultPackage + "." + svc
	}
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(svc))
	if err != nil {
		return nil, "", fmt.Errorf("no service %s in this build of wb (run `wb call` to list them)", svc)
	}
	sd, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, "", fmt.Errorf("%s is not a service", svc)
	}
	md := sd.Methods().ByName(protoreflect.Name(method))
	if md == nil {
		return nil, "", fmt.Errorf("service %s has no method %s", svc, method)
	}
	return md, "/" + svc + "/" + method, nil
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}

// newMessage prefers the generated type, so well-known types and enums
// print exactly as elsewhere; a dynamic message is the fallback.
func newMessage(d protoreflect.MessageDescriptor) proto.Message {
	if mt, err := protoregistry.GlobalTypes.FindMessageByName(d.FullName()); err == nil {
		return mt.New().Interface()
	}
	return dynamicpb.NewMessage(d)
}

// listMethods prints every workbench.v1 method this build knows.
func (a *app) listMethods() error {
	var lines []string
	protoregistry.GlobalFiles.RangeFilesByPackage(defaultPackage, func(fd protoreflect.FileDescriptor) bool {
		for i := range fd.Services().Len() {
			sd := fd.Services().Get(i)
			for j := range sd.Methods().Len() {
				m := sd.Methods().Get(j)
				suffix := ""
				if m.IsStreamingServer() {
					suffix = "  (server stream)"
				}
				lines = append(lines, fmt.Sprintf("%s/%s  %s -> %s%s", sd.Name(), m.Name(), m.Input().Name(), m.Output().Name(), suffix))
			}
		}
		return true
	})
	for _, l := range sorted(lines) {
		fmt.Fprintln(a.stdout, l)
	}
	return nil
}
