package profile

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// ConfigDir returns the directory for pinax config files.
func ConfigDir() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "pinax")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, ".pinax")
	}
	return filepath.Join(home, ".config", "pinax")
}

// SecretsPath returns the path to the user-level stored secrets file.
func SecretsPath() string {
	return filepath.Join(ConfigDir(), "secrets.yaml")
}

var secretsMu sync.Mutex

// EnsureStoredSecret returns a stable user-level secret reference, creating the
// secret once when it does not exist.
func EnsureStoredSecret(name string) (string, error) {
	secretsMu.Lock()
	defer secretsMu.Unlock()

	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, `/\\`) {
		return "", fmt.Errorf("invalid stored secret name")
	}
	secrets, err := loadSecrets()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(secrets[name]) == "" {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return "", fmt.Errorf("generate stored secret: %w", err)
		}
		secrets[name] = base64.RawURLEncoding.EncodeToString(raw)
		if err := saveSecrets(secrets); err != nil {
			return "", err
		}
	}
	return "stored://" + name, nil
}

func loadSecrets() (map[string]string, error) {
	data, err := os.ReadFile(SecretsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("read secrets file: %w", err)
	}
	var cfg struct {
		Secrets map[string]string `yaml:"secrets"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse secrets file: %w", err)
	}
	if cfg.Secrets == nil {
		cfg.Secrets = map[string]string{}
	}
	return cfg.Secrets, nil
}

func saveSecrets(secrets map[string]string) error {
	if err := os.MkdirAll(ConfigDir(), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	data, err := yaml.Marshal(struct {
		Secrets map[string]string `yaml:"secrets"`
	}{Secrets: secrets})
	if err != nil {
		return fmt.Errorf("marshal secrets: %w", err)
	}
	return os.WriteFile(SecretsPath(), data, 0o600)
}

// ResolveSecretRef resolves a secret reference to the actual secret value.
func ResolveSecretRef(ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	switch {
	case strings.HasPrefix(ref, "env://"):
		varName := strings.TrimPrefix(ref, "env://")
		val := os.Getenv(varName)
		if val == "" {
			return "", fmt.Errorf("environment variable %s is not set", varName)
		}
		return val, nil
	case strings.HasPrefix(ref, "keychain://"):
		return resolveKeychain(strings.TrimPrefix(ref, "keychain://"))
	case strings.HasPrefix(ref, "stored://"):
		name := strings.TrimPrefix(ref, "stored://")
		secrets, err := loadSecrets()
		if err != nil {
			return "", err
		}
		value := strings.TrimSpace(secrets[name])
		if value == "" {
			return "", fmt.Errorf("stored secret %s is not configured", name)
		}
		return value, nil
	case strings.HasPrefix(ref, "plain:"):
		return strings.TrimPrefix(ref, "plain:"), nil
	case strings.HasPrefix(ref, "profile://"):
		creds, err := LoadAWSStaticCredentials(strings.TrimPrefix(ref, "profile://"))
		if err != nil {
			return "", err
		}
		return creds.SecretAccessKey, nil
	default:
		return ref, nil
	}
}

func resolveKeychain(account string) (string, error) {
	service := "pinax"
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("security", "find-generic-password", "-s", service, "-a", account, "-w").Output()
		if err != nil {
			return "", fmt.Errorf("get secret from macOS Keychain: %w", err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if runtime.GOOS == "linux" {
		out, err := exec.Command("secret-tool", "lookup", "service", service, "account", account).Output()
		if err != nil {
			return "", fmt.Errorf("get secret from Linux secret-service: %w", err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	return "", fmt.Errorf("keychain is not supported on this operating system")
}

// AWSStaticCredentials is the static credential set from one AWS shared-credentials profile.
type AWSStaticCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

// LoadAWSStaticCredentials reads one AWS shared-credentials profile without shell execution.
func LoadAWSStaticCredentials(profileName string) (AWSStaticCredentials, error) {
	if strings.TrimSpace(profileName) == "" {
		return AWSStaticCredentials{}, fmt.Errorf("profile name is required")
	}
	path := strings.TrimSpace(os.Getenv("AWS_SHARED_CREDENTIALS_FILE"))
	if path == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return AWSStaticCredentials{}, fmt.Errorf("resolve home directory for AWS credentials: %w", err)
		}
		path = filepath.Join(homeDir, ".aws", "credentials")
	}
	file, err := os.Open(path)
	if err != nil {
		return AWSStaticCredentials{}, fmt.Errorf("read AWS credentials file %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	inSection := false
	credentials := AWSStaticCredentials{}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inSection = strings.TrimSpace(line[1:len(line)-1]) == profileName
			continue
		}
		if !inSection {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "aws_access_key_id":
			credentials.AccessKeyID = strings.TrimSpace(value)
		case "aws_secret_access_key":
			credentials.SecretAccessKey = strings.TrimSpace(value)
		case "aws_session_token", "aws_security_token":
			credentials.SessionToken = strings.TrimSpace(value)
		}
	}
	if err := scanner.Err(); err != nil {
		return AWSStaticCredentials{}, fmt.Errorf("scan AWS credentials file %s: %w", path, err)
	}
	if credentials.AccessKeyID == "" || credentials.SecretAccessKey == "" {
		return AWSStaticCredentials{}, fmt.Errorf("profile %q is missing required static credential fields in %s", profileName, path)
	}
	return credentials, nil
}
