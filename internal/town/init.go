package town

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/asitha-w/pw-town/assets"
)

// The town folder, relative to the town.
const (
	PrivDir    = ".pw"
	SecretsDir = ".pw/secrets"
	StateDir   = ".pw/state"
	WorkDir    = ".pw/work" // workers' work folders: mounted into docker runners, read by the local runner
	PGData     = ".pw/pgdata"
	// KnowledgeDir is the town's knowledge: one Markdown file per node, a git repository of its own
	// that only the core writes (docs/design/knowledge.md).
	KnowledgeDir = "knowledge"
)

// Secret files, relative to SecretsDir.
const (
	SecretTokensJSON = "core/tokens.json"
	SecretClaude     = "claude/token"
)

// TokenFile is the file of a caller's token (session, runner).
func TokenFile(role string) string { return "tokens/" + role }

// CredentialFile is the file of a runner's credential, on the runner's machine
// (docs/design/rings.md); RunnerFile, in a remote runner's folder, says which town and runner it is.
func CredentialFile(runner string) string { return "runners/" + runner }

const RunnerFile = "runner.json"

// DBPasswordFile is the file of a Postgres role's password (postgres, pw_core, pw_dbos).
func DBPasswordFile(role string) string { return "db/" + role }

// NewID is prefix + n characters of lower-case Crockford base32.
func NewID(prefix string, n int) string {
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%32]
	}
	return prefix + string(b)
}

func randSecret(prefix string) string { return prefix + strings.ToLower(rand.Text()) }

// InitOptions are pw init's flags.
type InitOptions struct {
	Name       string
	NoDiscover bool
}

var reBadName = regexp.MustCompile(`[^a-z0-9-]+`)

// Init turns dir into a town. It refuses a folder that already has town.yaml.
func Init(dir string, o InitOptions) (*Config, *Discovery, error) {
	if _, err := os.Stat(filepath.Join(dir, File)); err == nil {
		return nil, nil, fmt.Errorf("%s already has a town.yaml: shape it with pw config", dir)
	}
	abs, _ := filepath.Abs(dir)
	c := Defaults()
	c.ID = NewID("twn-", 6)
	c.Name = o.Name
	if c.Name == "" {
		c.Name = strings.Trim(reBadName.ReplaceAllString(strings.ToLower(filepath.Base(abs)), "-"), "-")
		if len(c.Name) > 32 {
			c.Name = c.Name[:32]
		}
		if c.Name == "" {
			c.Name = "town"
		}
	}
	c.Runners = []Runner{
		{Name: "workers", Where: "docker", Count: 1, Serves: []string{"agents:staff", "agents"}}, // the Mayor and workers: no connection
		{Name: "local", Where: "local", Serves: []string{"watches", "calls"}},                    // watch scripts, brokered commands and the Doctor run as you
	}
	if ps := c.Errors(); len(ps) > 0 {
		return nil, nil, fmt.Errorf("init: %s", ps[0])
	}
	for _, d := range []string{"watches", SecretsDir, StateDir, WorkDir, PGData} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, nil, err
		}
	}
	if err := os.Chmod(filepath.Join(dir, PrivDir), 0o700); err != nil {
		return nil, nil, err
	}
	if err := writeSecrets(dir); err != nil {
		return nil, nil, err
	}
	var disc *Discovery
	if !o.NoDiscover {
		disc = Discover()
	}
	b, err := c.Marshal()
	if err != nil {
		return nil, nil, err
	}
	b = disc.annotate(b)
	files := map[string][]byte{
		File:         b,
		".gitignore": []byte(".pw/\n"),
	}
	for name, body := range files {
		if err := writeNew(filepath.Join(dir, name), body, 0o644); err != nil {
			return nil, nil, err
		}
	}
	if err := WriteSkill(filepath.Join(dir, ".claude"), true); err != nil {
		return nil, nil, err
	}
	cfg, err := Load(dir)
	return cfg, disc, err
}

func writeNew(path string, b []byte, mode fs.FileMode) error {
	if _, err := os.Stat(path); err == nil && filepath.Base(path) == ".gitignore" {
		old, _ := os.ReadFile(path)
		if strings.Contains(string(old), ".pw/") {
			return nil
		}
		b = append(append(old, '\n'), b...)
	}
	return os.WriteFile(path, b, mode)
}

// writeSecrets makes the Postgres passwords, the core's signing key and the callers' tokens. The core
// reads token hashes (tokens.json), never the tokens.
func writeSecrets(dir string) error {
	sec := func(name string, b []byte) error {
		p := filepath.Join(dir, SecretsDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		return os.WriteFile(p, b, 0o600)
	}
	for _, r := range []string{"postgres", "pw_core", "pw_dbos"} {
		if err := sec(DBPasswordFile(r), []byte(strings.ToLower(rand.Text()))); err != nil {
			return err
		}
	}
	hashes := map[string]string{}
	for role, prefix := range map[string]string{"session": "pws_", "runner": "pwr_"} {
		tok := randSecret(prefix)
		if err := sec(TokenFile(role), []byte(tok+"\n")); err != nil {
			return err
		}
		hashes[role] = HashToken(tok)
	}
	b, _ := json.MarshalIndent(hashes, "", "  ")
	return sec(SecretTokensJSON, append(b, '\n'))
}

// WriteSkill writes the overseer's /pw skill to <claudeDir>/skills/pw/SKILL.md; keep leaves a
// SKILL.md already there as it is.
func WriteSkill(claudeDir string, keep bool) error {
	p := filepath.Join(claudeDir, "skills", "pw", "SKILL.md")
	if _, err := os.Stat(p); err == nil && keep {
		return nil
	}
	b, _ := assets.FS.ReadFile("skills/pw/SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

// SaveClaudeToken stores the Claude long-lived token in the town's secrets.
func SaveClaudeToken(dir, tok string) error { return WriteSecret(dir, SecretClaude, tok) }

// WriteSecret stores a secret file of the town (or of a runner's folder): mode 600, folders 700.
func WriteSecret(dir, name, value string) error {
	p := filepath.Join(dir, SecretsDir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(strings.TrimSpace(value)+"\n"), 0o600)
}

// ReadSecret reads a secret file of the town, trimmed.
func ReadSecret(dir, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, SecretsDir, name))
	return strings.TrimSpace(string(b)), err
}

// Find walks up from dir to the folder holding town.yaml; $PW_TOWN wins.
func Find(dir string) (string, error) {
	if t := os.Getenv("PW_TOWN"); t != "" {
		return t, nil
	}
	d, _ := filepath.Abs(dir)
	for {
		if _, err := os.Stat(filepath.Join(d, File)); err == nil {
			return d, nil
		}
		up := filepath.Dir(d)
		if up == d {
			return "", fmt.Errorf("not in a town (no town.yaml here or above); run pw init")
		}
		d = up
	}
}

// HashToken is the sha256 (hex) of a token, as tokens.json holds it.
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// PageKey is the key in the link to the town's page, made from the session token's hash: only the
// core (tokens.json) and the overseer's pw (the session token) can make it, never a runner, a
// container or the database. "" for no hash.
func PageKey(sessionHash string) string {
	if sessionHash == "" {
		return ""
	}
	m := hmac.New(sha256.New, []byte(sessionHash))
	m.Write([]byte("pw-page"))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// ConnectionDir is where a connection's login lives, relative to the town: kubectl
// `kubeconfig`, az `azure/` (AZURE_CONFIG_DIR), gh `token`.
func ConnectionDir(name string) string { return SecretsDir + "/connection/" + name }

// DBName is the town's database in its Postgres.
const DBName = "pwtown"

// DatabaseURL is the URL for role (postgres, pw_core, pw_dbos) at host:port, with the password
// from the town's secrets.
func DatabaseURL(dir, role, host string, port int) (string, error) {
	pw, err := ReadSecret(dir, DBPasswordFile(role))
	if err != nil {
		return "", err
	}
	db := DBName
	if role == "postgres" {
		db = "postgres"
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", role, pw, host, port, db), nil
}
