// Command library-seed imports the builder's existing skills (agents/skills,
// the Agent Plugins package the builder ships today) into the Library as
// organisation-scope entries, through LibraryService like any client.
//
//	go run ./cmd/library-seed --skills ../agents/skills --api workbench.example.com:443 \
//	    --token-file ~/.workbench-token --submit
//
// Each skill becomes an entry with a draft version at the package's version.
// With --submit each draft is also submitted for review, which opens a
// library_publish approval for the platform group; the person whose token is
// used cannot approve them. Running it again skips what already exists.
// --dry-run prints what it would do without a server.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
)

func main() {
	skills := flag.String("skills", "../agents/skills", "the Agent Plugins package to import")
	api := flag.String("api", "", "Workbench's gRPC address, host:port")
	plaintext := flag.Bool("plaintext", false, "connect without TLS (port-forwarded development servers only)")
	tokenFile := flag.String("token-file", "", "file holding a Workbench bearer token")
	submit := flag.Bool("submit", false, "also submit each new draft for review")
	dryRun := flag.Bool("dry-run", false, "list what would be imported, and stop")
	flag.Parse()
	if err := run(*skills, *api, *tokenFile, *plaintext, *submit, *dryRun); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type bearer string

func (b bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(b)}, nil
}
func (bearer) RequireTransportSecurity() bool { return false }

func run(dir, api, tokenFile string, plaintext, submit, dryRun bool) error {
	drafts, err := library.SkillsFromPlugin(os.DirFS(dir), "")
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	if dryRun {
		for _, d := range drafts {
			fmt.Printf("skill %s %s (%d files): %s\n", d.Name, d.Semver, len(d.Files), d.Description)
		}
		return nil
	}
	if api == "" || tokenFile == "" {
		return errors.New("--api and --token-file are required (or --dry-run)")
	}
	tok, err := os.ReadFile(tokenFile)
	if err != nil {
		return err
	}
	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if plaintext {
		creds = insecure.NewCredentials()
	}
	conn, err := grpc.NewClient(api, grpc.WithTransportCredentials(creds), grpc.WithPerRPCCredentials(bearer(strings.TrimSpace(string(tok)))))
	if err != nil {
		return err
	}
	defer conn.Close()
	c := wb.NewLibraryServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, d := range drafts {
		if err := seed(ctx, c, d, submit); err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
	}
	return nil
}

func seed(ctx context.Context, c wb.LibraryServiceClient, d library.Draft, submit bool) error {
	entryID, err := findOrCreate(ctx, c, d)
	if err != nil {
		return err
	}
	var m map[string]any
	_ = json.Unmarshal(d.Manifest, &m)
	manifest, err := structpb.NewStruct(m)
	if err != nil {
		return err
	}
	v, err := c.CreateLibraryVersion(ctx, &wb.CreateLibraryVersionRequest{EntryId: entryID, Semver: d.Semver, Manifest: manifest, Files: d.Files})
	if status.Code(err) == codes.FailedPrecondition {
		fmt.Printf("skill %s %s: already in the Library\n", d.Name, d.Semver)
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Printf("skill %s %s: drafted (%s)\n", d.Name, d.Semver, v.Version.Id)
	if !submit {
		return nil
	}
	s, err := c.SubmitLibraryVersion(ctx, &wb.SubmitLibraryVersionRequest{VersionId: v.Version.Id,
		Note: "Imported from agents/skills, where it already ships to the builder."})
	if err != nil {
		return err
	}
	fmt.Printf("skill %s %s: in review as %s, approval %s\n", d.Name, d.Semver, s.Version.OciRef, s.Approval.Id)
	return nil
}

func findOrCreate(ctx context.Context, c wb.LibraryServiceClient, d library.Draft) (string, error) {
	list, err := c.ListLibraryEntries(ctx, &wb.ListLibraryEntriesRequest{Kind: wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_SKILL,
		Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION, Query: d.Name, Page: &wb.PageRequest{PageSize: 200}})
	if err != nil {
		return "", err
	}
	for _, e := range list.Entries {
		if e.Name == d.Name {
			return e.Id, nil
		}
	}
	e, err := c.CreateLibraryEntry(ctx, &wb.CreateLibraryEntryRequest{Kind: wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_SKILL, Name: d.Name,
		Description: d.Description, Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION})
	if err != nil {
		return "", err
	}
	return e.Entry.Id, nil
}
