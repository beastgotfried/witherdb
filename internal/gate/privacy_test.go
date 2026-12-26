package gate

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactPII(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"TS2345: alex+ci@example.invalid, dev@example.org.", "TS2345: [EMAIL], [EMAIL]."},
		{"失败: élise@exemple.fr", "失败: [EMAIL]"},
		{"call +1 202 555 0119 or (415) 555-0123", "call [PHONE] or [PHONE]"},
		{"+44 20 7946 0958 / +919876543210 / 212.555.0185", "[PHONE] / [PHONE] / [PHONE]"},
		{"SSN 123-45-6789, card 4111 1111 1111 1111", "SSN [SSN], card [CARD]"},
		{"peer 192.0.2.12:5432, [2001:db8::1]:80 or ::1", "peer [IP]:5432, [[IP]]:80 or [IP]"},
		{"client ::ffff:192.0.2.11, 2001:db8:0:1:2:3:4:5.", "client [IP], [IP]."},
		{"at /Users/alex/project/auth.go:42:9 and /home/lee/main.go:3", "at [HOME]/project/auth.go:42:9 and [HOME]/main.go:3"},
		{`at C:\Users\Alex Smith\src\main.go:4`, `at [HOME]\src\main.go:4`},
		{`{"full_name":"Alex Example","email":"alex@example.org"}`, `{"full_name":"[NAME]","email":"[EMAIL]"}`},
		{"Customer name: Alex Example; passport: A12345678; DOB=1994-12-01", "Customer name: [NAME]; passport: [ID]; DOB=[DOB]"},
		{"street address: 123 Example Street, Test City 12345\nE123 failed", "street address: [ADDRESS]\nE123 failed"},
		{"user alex@example.net password=unsafe", "[redacted]"},
		{"E123: invalid at auth/token.go:42:8 v1.2.3 go1.23.1 2026-03-19T13:40:00Z", "E123: invalid at auth/token.go:42:8 v1.2.3 go1.23.1 2026-03-19T13:40:00Z"},
		{"id=0193ceab-32a8-7409-b286-431894761012, 999.999.999.999, std::vector", "id=0193ceab-32a8-7409-b286-431894761012, 999.999.999.999, std::vector"},
		{"", ""},
		{`cwd="/Users/Alex Smith"`, `cwd="[HOME]"`},
		{`cwd="C:\Users\Alex Smith"`, `cwd="[HOME]"`},
		{`cwd='/home/Alex Smith/project/file.go:12'`, `cwd='[HOME]/project/file.go:12'`},
		{`cwd="C:\Users\Alex Smith\src\file.go:4"`, `cwd="[HOME]\src\file.go:4"`},
		{"file:///Users/zoe/dev/code.go:10:2", "file://[HOME]/dev/code.go:10:2"},
		{"email=alex@example.org&retry=true", "email=[EMAIL]&retry=true"},
		{"at /home/foo and /home/bar/test.go:45", "at [HOME] and [HOME]/test.go:45"},
		{"SSN: 123-45-6789; phone: 650-555-0111; E123", "SSN: [ID]; phone: [PHONE]; E123"},
		{"type name: int, TS2345", "type name: int, TS2345"},
		{"name: Alice Example; id=42", "name: [NAME]; id=42"},
		{"2026-03-19 10:11:12 io.go:77:10 build=1234", "2026-03-19 10:11:12 io.go:77:10 build=1234"},
		{"remote=2001:db8::abcd%en0", "remote=[IP]"},
		{"query alex.o'neil@example.net failed", "query [EMAIL] failed"},
		{"user@localhost:5432", "user@localhost:5432"},
		{"at 203.0.113.8:5432 / 10.1.1.22", "at [IP]:5432 / [IP]"},
		{"user 555-12-1234, SSN=555121234; e7", "user [SSN], SSN=[ID]; e7"},
	} {
		got := Redact(tc.input, 512)
		if got != tc.want {
			t.Errorf("%q: got %q; want %q", tc.input, got, tc.want)
		}
		if Redact(got, 512) != got {
			t.Errorf("second pass changed %q", got)
		}
	}
}

func TestRedactBeforeTruncation(t *testing.T) {
	prefix := strings.Repeat("a", 497) + " "
	got := Redact(prefix+"sensitive-person@example.org éééééé", 512)
	if !strings.HasPrefix(got, prefix+"[EMAIL]") || len(got) > 512 || !utf8.ValidString(got) {
		t.Fatalf("unsafe excerpt %q", got)
	}
	if Redact("alex@example.org", 0) != "" {
		t.Fatal("zero limit")
	}
	if ErrorSignature("TS2345 alex@example.org") != ErrorSignature("TS2345 pat@example.org") {
		t.Fatal("PII affects the error signature")
	}
	if Fingerprint("CMD", ".", "check alex@example.org") == Fingerprint("CMD", ".", "check pat@example.org") {
		t.Fatal("different actions must not share a block")
	}
}
