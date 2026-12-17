package gitlab

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Durden-T/feishutune/internal/store"
)

const tokenFile = "gitlab_token"

// LoadToken reads GITLAB_TOKEN or the token saved by gitlab-login.
func LoadToken() (string, error) {
	if token := strings.TrimSpace(os.Getenv("GITLAB_TOKEN")); token != "" {
		return token, nil
	}
	dir, err := store.Dir()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(dir, tokenFile))
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("gitlab: read token: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", errors.New("gitlab: no token; run `feishutune gitlab-login` or set GITLAB_TOKEN")
	}
	return token, nil
}

// SaveToken writes the GitLab token to the data directory with mode 0600.
func SaveToken(token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("gitlab: empty token")
	}
	dir, err := store.Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("gitlab: create %s: %w", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, tokenFile), []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("gitlab: write token: %w", err)
	}
	return nil
}
