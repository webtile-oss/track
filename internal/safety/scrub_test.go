package safety

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

// Every secret literal below is a documented fake example shape, never a live credential.
func TestScrubTextRedactsEachSecretClass(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{ //nolint:gosec // G101: fake example secret used as a redaction fixture
			name:  "aws access key id",
			input: "key id AKIAIOSFODNN7EXAMPLE end",
			want:  "key id [REDACTED] end",
		},
		{ //nolint:gosec // G101: fake example secret used as a redaction fixture
			name:  "github personal access token",
			input: "push with ghp_16C7e42F292c6912E7710c838347Ae178B4a now",
			want:  "push with [REDACTED] now",
		},
		{
			name:  "github fine-grained token",
			input: "use github_pat_11ABCDEFG0123456789_abcdefghijklmnop please",
			want:  "use [REDACTED] please",
		},
		{ //nolint:gosec // G101: fake example secret used as a redaction fixture
			name:  "google api key",
			input: "maps AIzaSyD1234567890abcdefghijklmnopqrstuv ok",
			want:  "maps [REDACTED] ok",
		},
		{
			name:  "gitlab personal access token",
			input: "clone with glpat-abcdefghij0123456789 done",
			want:  "clone with [REDACTED] done",
		},
		{
			name:  "slack bot token",
			input: "bot xoxb-1234567890-abcdefGHIJKL posts",
			want:  "bot [REDACTED] posts",
		},
		{ //nolint:gosec // G101: fake example secret used as a redaction fixture
			name:  "stripe live key",
			input: "charge sk_live_4eC39HqLyjWDarjtT1zdp7dc now",
			want:  "charge [REDACTED] now",
		},
		{
			name:  "openai project key",
			input: "model sk-proj-abcdefghijklmnopqrstuvwx0123 set",
			want:  "model [REDACTED] set",
		},
		{
			name:  "anthropic api key",
			input: "client sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWx used",
			want:  "client [REDACTED] used",
		},
		{
			name:  "json web token",
			input: "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U sent",
			want:  "jwt [REDACTED] sent",
		},
		{
			name:  "bearer token",
			input: "Authorization: Bearer abcDEF123456789xyzABC",
			want:  "Authorization: Bearer [REDACTED]",
		},
		{
			name:  "basic authorization header",
			input: "Authorization: Basic dXNlcjpwYXNzd29yZA==",
			want:  "Authorization: Basic [REDACTED]",
		},
		{ //nolint:gosec // G101: fake example secret used as a redaction fixture
			name:  "pem private key block",
			input: "config\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA7ZxV\n-----END RSA PRIVATE KEY-----\ndone",
			want:  "config\n[REDACTED]\ndone",
		},
		{
			name:  "truncated pem private key block",
			input: "dump:\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG",
			want:  "dump:\n[REDACTED]",
		},
		{
			name:  "url embedded credentials",
			input: "connect postgres://admin:s3cr3tpass@db.internal:5432/app now",
			want:  "connect postgres://[REDACTED]@db.internal:5432/app now",
		},
		{
			name:  "generic key assignment",
			input: "OPENAI_API_KEY=abcdef123456 exported",
			want:  "OPENAI_API_KEY=[REDACTED] exported",
		},
		{
			name:  "quoted password assignment",
			input: `password: "hunter22!"`,
			want:  `password: "[REDACTED]"`,
		},
		{
			name:  "secret assignment",
			input: "client_secret=s3cr3tvalue9",
			want:  "client_secret=[REDACTED]",
		},
		{
			name:  "high entropy token",
			input: "saw q8Zr2TkLmN4xVb7WcYp3HjQs in logs",
			want:  "saw [REDACTED] in logs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, n := ScrubText(tc.input)
			if got != tc.want {
				t.Fatalf("ScrubText(%q) = %q, want %q", tc.input, got, tc.want)
			}
			if n != 1 {
				t.Fatalf("ScrubText(%q) count = %d, want 1", tc.input, n)
			}
		})
	}
}

func TestScrubTextLeavesBenignTextUnchanged(t *testing.T) {
	benign := []string{
		"panic: runtime error: index out of range [5] with length 3",
		"src/app.ts:14:7 - error TS2345: Argument of type 'string' is not assignable to parameter of type 'number'.",
		"Traceback (most recent call last):\n  File \"app.py\", line 3, in <module>\n    total = 1 / 0\nZeroDivisionError: division by zero",
		"commit 3f9a1c2b4d5e6f708192a3b4c5d6e7f8a9b0c1d2 fixed the parser",
		"digest sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 recorded",
		"request id 123e4567-e89b-12d3-a456-426614174000 failed",
		"file /home/bokroxy/Documents/GitHub/worktrees/webtile-track/pi-worktree-934f9423-ff86-40c9-b1f9-ef59169104c5-s0-0/internal/safety/scrub.go:42",
		"TestScrubTextRedactsEachSecretClassWithExpectedCounts failed",
		"getUserAccountByIdentifierFromDatabase2 returned nil",
		"token = os.Getenv(\"CI_TOKEN\") is read at startup",
		"the keyboard layout is us",
		"Basic configuration is loaded from defaults",
		"KeyError: 'tenant_id'",
		"TokenError: 'expired_session'",
		"SecretError: 'missing_vault_path'",
		"PasswordException: 'complexity_check_failed'",
		"InvalidKeyWarning: 'duplicate_header_name'",
		"SecretViolation: 'rotation_policy_missed'",
	}
	for _, text := range benign {
		got, n := ScrubText(text)
		if n != 0 || got != text {
			t.Fatalf("ScrubText(%q) = (%q, %d), want unchanged with count 0", text, got, n)
		}
	}
}

func TestScrubTextStillRedactsRealSecretInsideExceptionMessage(t *testing.T) {
	input := "KeyError: 'AKIAIOSFODNN7EXAMPLE'" //nolint:gosec // G101: fake example secret used as a redaction fixture
	got, n := ScrubText(input)
	if n != 1 || got != "KeyError: '[REDACTED]'" {
		t.Fatalf("ScrubText(%q) = (%q, %d), want redacted AWS key", input, got, n)
	}
}

func TestScrubTextCountsEveryReplacement(t *testing.T) {
	input := "AKIAIOSFODNN7EXAMPLE and ghp_16C7e42F292c6912E7710c838347Ae178B4a and TOKEN=abcdef99" //nolint:gosec // G101: fake example secrets used as redaction fixtures
	want := "[REDACTED] and [REDACTED] and TOKEN=[REDACTED]"
	got, n := ScrubText(input)
	if got != want || n != 3 {
		t.Fatalf("ScrubText = (%q, %d), want (%q, 3)", got, n, want)
	}
}

func TestScrubCardRedactsFreeTextFieldsAndKeepsHashes(t *testing.T) {
	card := model.Card{ //nolint:gosec // G101: fake example secrets used as redaction fixtures
		Title:       "leaked AKIAIOSFODNN7EXAMPLE key",
		Signature:   model.Signature{ErrorPattern: "auth failed", FPApp: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", FPAll: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", DiagCode: "E0382", Files: []string{"internal/auth.go"}},
		RootCause:   "token=abcdef99 was pasted",
		DeadEnds:    []string{"tried ghp_16C7e42F292c6912E7710c838347Ae178B4a"},
		FixPattern:  "rotate keys",
		Verify:      model.Verify{Repro: "go test ./...", Confirm: "curl -H 'Authorization: Bearer abcDEF123456789xyzABC' x"},
		Provenance:  model.Provenance{DriftReason: "plain drift"},
		BlastRadius: []string{"config leaks password=hunter22"},
	}
	n := ScrubCard(&card)
	if n != 5 {
		t.Fatalf("ScrubCard count = %d, want 5", n)
	}
	if card.Title != "leaked [REDACTED] key" || card.RootCause != "token=[REDACTED] was pasted" {
		t.Fatalf("unexpected scrubbed title/root cause: %q / %q", card.Title, card.RootCause)
	}
	if card.Signature.FPApp != "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08" || card.Signature.DiagCode != "E0382" {
		t.Fatalf("hash or diagnostic code was modified: %+v", card.Signature)
	}
	if card.Verify.Repro != "go test ./..." {
		t.Fatalf("repro command changed: %q", card.Verify.Repro)
	}
	if card.Verify.Confirm != "curl -H 'Authorization: Bearer [REDACTED]' x" {
		t.Fatalf("confirm command = %q", card.Verify.Confirm)
	}
	if ScrubCard(nil) != 0 {
		t.Fatal("ScrubCard(nil) must return 0")
	}
}

func TestScrubTextIsCleanAfterRedaction(t *testing.T) {
	inputs := []string{
		"AKIAIOSFODNN7EXAMPLE",
		"OPENAI_API_KEY=abcdef123456",
		"saw q8Zr2TkLmN4xVb7WcYp3HjQs in logs",
	}
	for _, input := range inputs {
		once, _ := ScrubText(input)
		twice, n := ScrubText(once)
		if n != 0 || twice != once {
			t.Fatalf("second pass over %q = (%q, %d), want unchanged", once, twice, n)
		}
	}
}

func FuzzScrubSecrets(f *testing.F) {
	seeds := []string{
		"AKIAIOSFODNN7EXAMPLE",
		"postgres://admin:s3cr3tpass@db.internal/app",
		"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG",
		"Authorization: Bearer abcDEF123456789xyzABC",
		"OPENAI_API_KEY=abcdef123456",
		"saw q8Zr2TkLmN4xVb7WcYp3HjQs in logs",
		"plain text with no secrets",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		got, n := ScrubText(input)
		if n < 0 {
			t.Fatalf("negative redaction count %d", n)
		}
		if n == 0 && got != input {
			t.Fatalf("count 0 but text changed: %q -> %q", input, got)
		}
		if utf8.ValidString(input) && !utf8.ValidString(got) {
			t.Fatalf("scrubbing produced invalid UTF-8 from %q", input)
		}
		if strings.Contains(got, "\x00") && !strings.Contains(input, "\x00") {
			t.Fatalf("scrubbing introduced a NUL byte")
		}
	})
}
