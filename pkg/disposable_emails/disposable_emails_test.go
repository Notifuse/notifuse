package disposable_emails

import (
	"testing"
)

func TestIsDisposableEmail(t *testing.T) {
	tests := []struct {
		email string
		want  bool
	}{
		{email: "test@example.com", want: false},
		{email: "0-180.com", want: true},
	}

	for _, test := range tests {
		if got := IsDisposableEmail(test.email); got != test.want {
			t.Errorf("IsDisposableEmail(%q) = %v, want %v", test.email, got, test.want)
		}
	}
}

func TestIsDisposableEmailFindsEveryListedDomain(t *testing.T) {
	for _, d := range disposableEmails {
		if !IsDisposableEmail(d) {
			t.Fatalf("IsDisposableEmail(%q) = false for a listed domain", d)
		}
	}
	for _, d := range []string{"", "acme.com", "0-180.com.", "0-180.COM", "x@0-180.com"} {
		if IsDisposableEmail(d) {
			t.Errorf("IsDisposableEmail(%q) = true, want false: only exact listed domains match", d)
		}
	}
}

func BenchmarkIsDisposableEmail(b *testing.B) {
	for i := 0; i < b.N; i++ {
		IsDisposableEmail("acme.com")
	}
}
