package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Settings is what `wb login` remembers about where Workbench is and how to
// sign in to it. Nothing in it is a credential: a device-flow client is a
// public client, and Google's "client secret" for one is documented as not
// secret. It still lives with 0600 permissions beside the tokens.
type Settings struct {
	// Server is the public origin, e.g. https://workbench.example.com.
	Server string `json:"server"`
	// APIPath is where nginx serves the API on that origin (gRPC-Web).
	APIPath string `json:"apiPath,omitempty"`
	// Transport is "grpc-web" (through the public ingress) or "grpc" (native
	// gRPC over HTTP/2, e.g. a port-forward to the controller).
	Transport string `json:"transport,omitempty"`
	// Issuer is the OIDC issuer whose discovery document names the device
	// authorization and token endpoints. The server must trust it as a
	// company issuer with ClientID among its audiences.
	Issuer       string   `json:"issuer"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	// UseAccessToken sends the access token instead of the ID token, for an
	// issuer whose access tokens are JWTs with an audience the server trusts
	// (an Entra app exposing an API). The default, the ID token, works with
	// any OIDC issuer.
	UseAccessToken bool `json:"useAccessToken,omitempty"`
	// Agent is the default agent for `wb chat`, as namespace/name.
	Agent string `json:"agent,omitempty"`
	// Crew is the crew `wb auth login --crew` chose, by its handle: the
	// default for commands that work in one crew, such as a CI key.
	Crew string `json:"crew,omitempty"`
}

const (
	transportGRPCWeb = "grpc-web"
	transportGRPC    = "grpc"
	defaultAPIPath   = "/api"
)

var defaultScopes = []string{"openid", "email", "profile"}

func (s Settings) scopes() []string {
	if len(s.Scopes) == 0 {
		return defaultScopes
	}
	return s.Scopes
}

func (s Settings) apiPath() string {
	if s.APIPath == "" {
		return defaultAPIPath
	}
	return "/" + strings.Trim(s.APIPath, "/")
}

func (s Settings) transport() string {
	if s.Transport == "" {
		return transportGRPCWeb
	}
	return s.Transport
}

// Tokens are the result of a sign-in. They are bearer credentials and are
// written only with 0600 permissions.
type Tokens struct {
	AccessToken  string    `json:"accessToken,omitempty"`
	IDToken      string    `json:"idToken,omitempty"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	// Issuer and ClientID record what the tokens were issued for, so a
	// changed configuration is noticed instead of sending a stale token.
	Issuer   string `json:"issuer"`
	ClientID string `json:"clientId"`
}

const (
	settingsFile = "config.json"
	tokensFile   = "tokens.json"
)

// configDir is $WB_CONFIG_DIR, or <user config dir>/workbench
// (~/.config/workbench on Linux, ~/Library/Application Support/workbench on
// macOS, %AppData%\workbench on Windows).
func configDir() (string, error) {
	if d := os.Getenv("WB_CONFIG_DIR"); d != "" {
		return d, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "workbench"), nil
}

func readJSON(dir, name string, v any) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
	}
	return true, nil
}

// writeJSON replaces the file atomically with 0600 permissions, creating the
// directory 0700. The temporary file is created 0600 too, so the token is
// never readable by others even for a moment.
func writeJSON(dir, name string, v any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

func removeFile(dir, name string) error {
	err := os.Remove(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
