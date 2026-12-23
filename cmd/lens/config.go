package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// credentials is what `lens login` stores. The token only works for URL, so it is never
// sent to another server.
type credentials struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Email string `json:"email,omitempty"`
}

func credentialsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "lens", "credentials.json"), nil
}

func readCredentials() (credentials, error) {
	var c credentials
	path, err := credentialsPath()
	if err != nil {
		return c, nil // no home directory: LENS_TOKEN still works
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(path + " is not valid JSON. Run lens login again.")
	}
	return c, nil
}

func saveCredentials(c credentials) (string, error) {
	path, err := credentialsPath()
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", err
	}
	return path, writePrivate(path, append(b, '\n'))
}

// writePrivate replaces path in one step with a file only the user can read.
func writePrivate(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".lens-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (a *app) loadCredentials() error {
	saved, err := readCredentials()
	if err != nil {
		return err
	}
	if a.url == "" {
		a.url = a.getenv("LENS_URL")
	}
	if a.url == "" {
		a.url = saved.URL
	}
	if a.url == "" {
		a.url = defaultURL
	}
	if a.url, err = cleanURL(a.url); err != nil {
		return err
	}
	if a.org == "" {
		a.org = a.getenv("LENS_ORG")
	}
	a.token = a.getenv("LENS_TOKEN")
	if a.token == "" && saved.URL == a.url {
		a.token = saved.Token
	}
	return nil
}

func cleanURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimRight(s, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", usagef("%q is not a server URL like https://lens.example.com", s)
	}
	if u.Scheme == "https" {
		return u.String(), nil
	}
	host := u.Hostname()
	if u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback()) {
		return u.String(), nil
	}
	return "", usagef("%s must use https, because requests carry your token", s)
}
