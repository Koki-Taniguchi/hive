package memory

import (
	"strings"
	"testing"
	"time"
)

func TestSecretFindsValuesNotMentions(t *testing.T) {
	for _, text := range []string{
		"password: hunter2", `{"password":"letmein"}`, "password: P@ssword!", "WEBHOOK_SECRET=super-secret-value", "Authorization: Basic dXNlcjpwYXNz", "Authorization: Bearer ABCDEFGHIJKLMNOP", "postgres://app:pa$$w0rd@db/app",
		"PASSWORD_PROD=hunter2", "DB credentials: password: hunter2", "Authorization: Basic dTpw", `{"token":"Keychain","password":"hunter2"}`, "**パスワード**: `hunter2`", "API key (staging): 8f3a9c2d1e5b", "DB_PASSWORD=postgres", `"password": "s3cr3t!"`, "パスワードは hunter2 です", "暗証番号：4821", "OTP is 123456",
		"api_key=abcd1234efgh", "API キーは 9f8e7d6c5b4a3210", "GITHUB_TOKEN: 8f3a9c2d1e5b", "トークン：a1b2c3d4e5", "secret_key_base=1a2b3c4d5e6f",
		"max_tokens: 4096, token: 8f3a9c2d1e5b", "Authorization: Bearer 8f3a9c2d1e5b7a6f4d", "sk-1234567890abcdef1234",
		"postgres://app:s3cret@db.internal/app", "redis://:s3cret@cache", "AKIAIOSFODNN7EXAMPLE", "glpat-abcdefghijklmnopqrst", "-----BEGIN RSA PRIVATE KEY-----\nMIIE", "use Zk3nQ8vT1xLp7RwYb5HdJ2mCs9FgAe4U for staging",
	} {
		if !Secret(text) {
			t.Errorf("accepted %q", text)
		}
	}
	for _, text := range []string{
		"", "The password is stored in the Keychain.", "パスワードは 1Password に保存する", "パスワードは 8〜64 文字で、argon2id でハッシュ化する",
		"password: argon2id", "password: required", "password_policy=required", "PASSWORD_STORE=keychain", "password_file=config/defaults.yml", "if token==expectedToken", "TOKEN=your-token-here", "Authorization: Basic auth", "Authorization: Bearer token を付ける", "Authorization: Basic 認証を使う", "/tmp/Build-01a2a884-487b-79b0-988a-891f683db1e2/docs", "password: ***", "**token**: `~/.netrc`", "`token`（JWT）は 15 分で失効する", "PASSWORD=$DB_PASSWORD", "password=<your password>", "パスワード変更: 2026-12-25",
		"トークンは Keychain に保存し、15 分で失効する", "max_tokens: 128000", "access token: base64-encoded, HS256", "secret: prod/cerberus-db1/password",
		"cookie: SameSite=Lax; HttpOnly", "token: ~/.config/app2/token.json", "Authorization: Bearer <token>", "Authorization: Bearer <your-own-token>", "bearer authentication-required",
		"秘密鍵は AWS KMS で管理する", "会話 ID は 20261225 で始まる。問い合わせは dev@example.com、https://example.com/docs?id=1234567",
		"postgres://app:<password>@db/app", "postgres://app:${DB_PASSWORD}@db/app", "http://localhost:8080/@scope", "commit be447cf0d1e2f3a4b5c6d7e8f90a1b2c3d4e5f60 で直した", "/Users/dev/work/hive/internal/terminal/translate_replace_test.go",
		"TestMemoryWriteReturnsTypedValidationSensitiveAndFullErrors404", "uuid 01a2a884-487b-79b0-988a-891f683db1e2", "CLAUDE_CODE_DISABLE_AUTO_MEMORY_2026_12_25", "DeepSeek-4.1-Flash-0731-AtomicChat-Uncensored-Q4_K-Fast",
	} {
		if Secret(text) {
			t.Errorf("rejected %q", text)
		}
	}
	// One secret among many harmless lines is enough.
	if !Secret(strings.Repeat("token: Keychain\n", 100) + "token: 8f3a9c2d1e5b") {
		t.Error("missed the last line")
	}
}

func TestSecretLimits(t *testing.T) {
	const filler = "-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		text string
		want bool
	}{
		// A password needs 4 characters, without the punctuation after it.
		{"password: abc1", true}, {"password: ab1", false}, {"password: ab1.", false}, {"password=abcd", true}, {"password=abc", false},
		// Any other value needs 8, and a plain word needs the whole label and "=".
		{"token: a1b2c3d4", true}, {"token: a1b2c3d", false}, {"token=abcdefgh", true}, {"token=abcdefg", false},
		{"token: abcdefgh", false}, {"token_type=abcdefgh", false}, {"token=token: hunter2 password: hunter2", true}, {"token: password: hunter2", true},
		{"トークンis-x12345678 is ：", true}, // the value decides where the name of the label ends
		{"send bearer 9f8e7d6c5b4a3210", true}, {"send bearer production-server-name", false}, {"send bearer ~/9f8e7d6c5b4a3210", false},
		// The first KiB of a value decides.
		{"token: " + strings.Repeat("a", 1022) + "1b", true}, {"token: " + strings.Repeat("a", 1023) + "1b", false},
		{"password_file=" + strings.Repeat("node_modules/lib/", 61) + "config.yml", false},
		// Some letters outside ASCII are another case of k and s.
		{"password=\u212aey9", true}, {"password=pa\u017f\u017f12", true},
		// A long run needs a part of 12 characters with 4 digits and both cases.
		{"aB1c2D3e4fGh" + filler, true}, {"aB1c2D3e4fG" + filler, false}, {"aB1c2D3eXfGh" + filler, false},
		{"ab1c2d3e4fgh" + filler, false}, {"AB1C2D3E4FGH" + filler, false},
	} {
		if got := Secret(tc.text); got != tc.want {
			t.Errorf("%q: %v", tc.text, got)
		}
	}
}

// The label of every value starts within the value before it.
func TestSecretReadsManyLabelsOnce(t *testing.T) {
	for _, unit := range []string{"token:/", "password:/", "token:a/", "otp:a ", "password:"} {
		if Secret(strings.Repeat(unit, 500)) {
			t.Errorf("%q repeated", unit)
		}
	}
	if testing.Short() {
		return
	}
	start := time.Now()
	Secret(strings.Repeat("token:/", 10_000))
	if took := time.Since(start); took > 30*time.Second { // a tenth of a second without -race
		t.Errorf("took %v", took)
	}
}

func TestSecretNoteReadsTheNameAsALabel(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"DB_PASSWORD", "hunter2", true}, {"DB_PASSWORD", " letmein\n", true}, {"token", "password: hunter2", true}, {"password=hunter2", "remember", true},
		{"db-password", "Rotate it every month with Terraform.", false}, {"db-password", "Keychainに保存する", false}, {"db-password", "1Password", false},
		{"token", "Keychain", true}, {"token", "Stored in the Keychain", false}, {"formatter", "gofmt", false},
	} {
		if got := SecretNote(tc.name, tc.text); got != tc.want {
			t.Errorf("%q, %q: %v", tc.name, tc.text, got)
		}
	}
}
