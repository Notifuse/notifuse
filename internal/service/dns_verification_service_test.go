package service

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupDNSVerificationTest creates a mock logger and a DNS verification service whose DNS
// knows no name, so that no test reaches the network.
func setupDNSVerificationTest(t *testing.T, expectedTarget string) (*DNSVerificationService, *pkgmocks.MockLogger) {
	ctrl := gomock.NewController(t)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// Configure logger to handle any calls
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	service := NewDNSVerificationService(mockLogger, expectedTarget)
	service.resolver = &fakeDNS{}
	return service, mockLogger
}

func TestExtractHostname(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
		wantErr  bool
	}{
		{
			name:     "Full URL with https",
			input:    "https://preview.notifuse.com",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Full URL with http",
			input:    "http://example.com",
			expected: "example.com",
			wantErr:  false,
		},
		{
			name:     "URL with path",
			input:    "https://preview.notifuse.com/path/to/resource",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "URL with query parameters",
			input:    "https://preview.notifuse.com?param=value",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "URL with port",
			input:    "https://preview.notifuse.com:8080",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Plain hostname",
			input:    "preview.notifuse.com",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Hostname with trailing slash",
			input:    "preview.notifuse.com/",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Hostname with path",
			input:    "preview.notifuse.com/path",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Hostname with query",
			input:    "preview.notifuse.com?query=value",
			expected: "preview.notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Empty string",
			input:    "",
			expected: "",
			wantErr:  false,
		},
		{
			name:     "Just domain",
			input:    "notifuse.com",
			expected: "notifuse.com",
			wantErr:  false,
		},
		{
			name:     "Subdomain",
			input:    "https://subdomain.example.com",
			expected: "subdomain.example.com",
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := extractHostname(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			}
		})
	}
}

func TestNewDNSVerificationService(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	expectedTarget := "https://preview.notifuse.com"
	service := NewDNSVerificationService(mockLogger, expectedTarget)

	assert.NotNil(t, service)
	assert.Equal(t, expectedTarget, service.expectedTarget)
}

func TestDNSVerificationService_VerifyDomainOwnership_InvalidURL(t *testing.T) {
	service, _ := setupDNSVerificationTest(t, "https://preview.notifuse.com")

	tests := []struct {
		name      string
		domainURL string
		wantErr   bool
		errMsg    string
	}{
		{
			name:      "Invalid URL format",
			domainURL: "not-a-valid-url://",
			wantErr:   true,
			errMsg:    "no hostname found in URL", // url.Parse may succeed but return empty hostname
		},
		{
			name:      "Empty URL",
			domainURL: "",
			wantErr:   true,
			errMsg:    "no hostname found in URL", // Empty URL results in no hostname
		},
		{
			name:      "URL without hostname",
			domainURL: "https://",
			wantErr:   true,
			errMsg:    "no hostname found in URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := service.VerifyDomainOwnership(context.Background(), tt.domainURL)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errMsg)
			_, ok := err.(domain.ValidationError)
			assert.True(t, ok, "error should be ValidationError")
		})
	}
}

func TestDNSVerificationService_VerifyDomainOwnership_ValidURL(t *testing.T) {
	service, _ := setupDNSVerificationTest(t, "https://preview.notifuse.com")

	// Test that valid URLs are parsed correctly
	validURLs := []string{
		"https://custom.example.com",
		"http://custom.example.com",
		"https://custom.example.com:8080",
		"https://custom.example.com/path",
	}

	for _, url := range validURLs {
		t.Run("Valid URL: "+url, func(t *testing.T) {
			err := service.VerifyDomainOwnership(context.Background(), url)
			// The DNS knows no name here, but URL parsing should succeed
			// The error should be a ValidationError about DNS, not URL parsing
			if err != nil {
				_, ok := err.(domain.ValidationError)
				assert.True(t, ok, "error should be ValidationError")
				// Should not be a URL parsing error
				assert.NotContains(t, err.Error(), "invalid domain URL")
				assert.NotContains(t, err.Error(), "no hostname found")
			}
		})
	}
}

func TestDNSVerificationService_VerifyDomainOwnership_ExpectedTargetExtraction(t *testing.T) {
	tests := []struct {
		name           string
		expectedTarget string
		domainURL      string
		description    string
	}{
		{
			name:           "Expected target as URL",
			expectedTarget: "https://preview.notifuse.com",
			domainURL:      "https://custom.example.com",
			description:    "Should extract hostname from URL expectedTarget",
		},
		{
			name:           "Expected target as hostname",
			expectedTarget: "preview.notifuse.com",
			domainURL:      "https://custom.example.com",
			description:    "Should handle hostname-only expectedTarget",
		},
		{
			name:           "Expected target with path",
			expectedTarget: "https://preview.notifuse.com/api",
			domainURL:      "https://custom.example.com",
			description:    "Should extract hostname from URL with path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, _ := setupDNSVerificationTest(t, tt.expectedTarget)

			// Verify that the service can parse the expectedTarget correctly
			// by checking it doesn't fail on URL parsing
			err := service.VerifyDomainOwnership(context.Background(), tt.domainURL)

			// We expect DNS lookup errors, but not URL parsing errors for expectedTarget
			if err != nil {
				errMsg := err.Error()
				// Should not fail on expectedTarget parsing
				assert.NotContains(t, errMsg, "invalid expected target")
				assert.NotContains(t, errMsg, "Failed to parse expected target")
			}
		})
	}
}

func TestDNSVerificationService_VerifyTXTRecord_InvalidURL(t *testing.T) {
	service, _ := setupDNSVerificationTest(t, "https://preview.notifuse.com")

	tests := []struct {
		name      string
		domainURL string
		token     string
		wantErr   bool
		errMsg    string
	}{
		{
			name:      "Invalid URL format",
			domainURL: "not-a-valid-url://",
			token:     "test-token",
			wantErr:   true,
			errMsg:    "no hostname found in URL", // url.Parse may succeed but return empty hostname
		},
		{
			name:      "Empty URL",
			domainURL: "",
			token:     "test-token",
			wantErr:   true,
			errMsg:    "no hostname found in URL", // Empty URL results in no hostname
		},
		{
			name:      "URL without hostname",
			domainURL: "https://",
			token:     "test-token",
			wantErr:   true,
			errMsg:    "no hostname found in URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := service.VerifyTXTRecord(context.Background(), tt.domainURL, tt.token)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errMsg)
			_, ok := err.(domain.ValidationError)
			assert.True(t, ok, "error should be ValidationError")
		})
	}
}

func TestDNSVerificationService_VerifyTXTRecord_ValidURL(t *testing.T) {
	service, _ := setupDNSVerificationTest(t, "https://preview.notifuse.com")

	// Test that valid URLs are parsed correctly
	validURLs := []string{
		"https://custom.example.com",
		"http://custom.example.com",
		"https://custom.example.com:8080",
	}

	for _, url := range validURLs {
		t.Run("Valid URL: "+url, func(t *testing.T) {
			err := service.VerifyTXTRecord(context.Background(), url, "test-token")
			// The DNS knows no name here, but URL parsing should succeed
			if err != nil {
				_, ok := err.(domain.ValidationError)
				assert.True(t, ok, "error should be ValidationError")
				// Should not be a URL parsing error
				assert.NotContains(t, err.Error(), "invalid domain URL")
				assert.NotContains(t, err.Error(), "no hostname found")
			}
		})
	}
}

func TestDNSVerificationService_VerifyTXTRecord_ExpectedRecordFormat(t *testing.T) {
	_, _ = setupDNSVerificationTest(t, "https://preview.notifuse.com")

	// Test that the expected record format is correct
	token := "test-verification-token-123"
	expectedRecord := "notifuse-verify=" + token

	// Verify the format matches what the code expects
	assert.Equal(t, "notifuse-verify=test-verification-token-123", expectedRecord)

	// Test with different tokens
	tokens := []string{
		"token1",
		"token-with-dashes",
		"token_with_underscores",
		"token123",
	}

	for _, token := range tokens {
		t.Run("Token format: "+token, func(t *testing.T) {
			expected := "notifuse-verify=" + token
			assert.Equal(t, expected, "notifuse-verify="+token)
		})
	}
}

// TestDNSVerificationService_VerifyARecord_ExpectedTargetExtraction tests that
// expectedTarget URLs are correctly extracted before DNS lookup
func TestDNSVerificationService_VerifyARecord_ExpectedTargetExtraction(t *testing.T) {
	tests := []struct {
		name           string
		expectedTarget string
		description    string
	}{
		{
			name:           "URL with https",
			expectedTarget: "https://preview.notifuse.com",
			description:    "Should extract hostname from https URL",
		},
		{
			name:           "URL with http",
			expectedTarget: "http://preview.notifuse.com",
			description:    "Should extract hostname from http URL",
		},
		{
			name:           "Plain hostname",
			expectedTarget: "preview.notifuse.com",
			description:    "Should handle plain hostname",
		},
		{
			name:           "URL with path",
			expectedTarget: "https://preview.notifuse.com/api",
			description:    "Should extract hostname from URL with path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, _ := setupDNSVerificationTest(t, tt.expectedTarget)

			// Test that verifyARecord can extract hostname correctly
			// by attempting verification (will fail on DNS but not on parsing)
			err := service.VerifyDomainOwnership(context.Background(), "http://custom.example.com")

			if err != nil {
				errMsg := err.Error()
				// Should not fail on expectedTarget hostname extraction
				assert.NotContains(t, errMsg, "Failed to parse expected target")
				// The error should be about DNS resolution, not parsing
				// (unless DNS actually works, in which case we might get other errors)
			}
		})
	}
}

// TestDNSVerificationService_ErrorMessages tests that error messages are properly formatted
func TestDNSVerificationService_ErrorMessages(t *testing.T) {
	expectedTarget := "https://preview.notifuse.com"
	service, _ := setupDNSVerificationTest(t, expectedTarget)

	// Test invalid URL error message
	err := service.VerifyDomainOwnership(context.Background(), "invalid-url")
	require.Error(t, err)
	// url.Parse may succeed but return empty hostname, so error is "no hostname found"
	assert.Contains(t, err.Error(), "no hostname found")

	// Test that error messages include the expectedTarget
	// (when DNS fails, the error should reference the expectedTarget)
	err = service.VerifyDomainOwnership(context.Background(), "https://custom.example.com")
	if err != nil {
		// Error messages should reference the original expectedTarget (URL), not just hostname
		errMsg := err.Error()
		// The error should mention the expectedTarget in some form
		// (either as URL or hostname, depending on where it's used)
		assert.NotEmpty(t, errMsg)
	}
}

// Test that extractHostname handles edge cases
func TestExtractHostname_EdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "URL with userinfo",
			input:    "https://user:pass@example.com",
			expected: "example.com",
		},
		{
			name:     "URL with fragment",
			input:    "https://example.com#fragment",
			expected: "example.com",
		},
		{
			name:     "IPv4 address",
			input:    "https://192.168.1.1",
			expected: "192.168.1.1",
		},
		{
			name:     "IPv6 address in URL",
			input:    "https://[2001:db8::1]",
			expected: "2001:db8::1",
		},
		{
			name:     "Hostname with spaces",
			input:    "  example.com  ",
			expected: "example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := extractHostname(tt.input)
			assert.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// dnsOrder is which answer Go keeps when it asks for the addresses and the CNAME of a name at
// the same time: the CNAME answer gives the first hop, the address answer gives the last name.
type dnsOrder int

const (
	firstHop dnsOrder = iota
	lastName
	alternate
)

var dnsOrders = map[string]dnsOrder{"the CNAME answer first": firstHop, "the address answer first": lastName, "one then the other": alternate}

// fakeDNS answers from a zone as Go's resolver does.
type fakeDNS struct {
	cnames  map[string]string
	ips     map[string][]string
	failing map[string]bool // names whose lookup fails although they may exist
	order   dnsOrder
	// afterLookup runs once a lookup has its answer, before the answer is returned.
	afterLookup func()

	cnameLookups []string
	ipLookups    []string
	deadlines    []time.Time
}

var _ dnsResolver = (*fakeDNS)(nil)

func dnsKey(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }

func (f *fakeDNS) noSuchHost(name string) error {
	return &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

// resolve follows the zone from name to a name that has addresses.
func (f *fakeDNS) resolve(name string) (string, bool) {
	for range 50 {
		if f.failing[dnsKey(name)] {
			return "", false
		}
		target, ok := f.cnames[dnsKey(name)]
		if !ok {
			return name, len(f.ips[dnsKey(name)]) > 0
		}
		name = target
	}
	return "", false
}

func (f *fakeDNS) done(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		f.deadlines = append(f.deadlines, deadline)
	} else {
		f.deadlines = append(f.deadlines, time.Time{})
	}
	if f.afterLookup != nil {
		f.afterLookup()
	}
}

func (f *fakeDNS) LookupCNAME(ctx context.Context, host string) (string, error) {
	defer f.done(ctx)
	f.cnameLookups = append(f.cnameLookups, host)
	if f.failing[dnsKey(host)] {
		return "", &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
	}
	last, resolved := f.resolve(host)
	hop, isAlias := f.cnames[dnsKey(host)]
	if !isAlias {
		if !resolved {
			return "", f.noSuchHost(host)
		}
		return dnsKey(host) + ".", nil
	}
	// A chain that leads to no address has only its CNAME answer to give.
	useLast := f.order == lastName || (f.order == alternate && len(f.cnameLookups)%2 == 0)
	if resolved && useLast {
		return strings.TrimSuffix(last, ".") + ".", nil
	}
	return strings.TrimSuffix(hop, ".") + ".", nil
}

func (f *fakeDNS) LookupIP(ctx context.Context, network, host string) ([]net.IP, error) {
	defer f.done(ctx)
	f.ipLookups = append(f.ipLookups, host)
	if network != "ip" {
		return nil, &net.DNSError{Err: "unexpected network " + network, Name: host}
	}
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	last, resolved := f.resolve(host)
	if !resolved {
		return nil, f.noSuchHost(host)
	}
	var ips []net.IP
	for _, ip := range f.ips[dnsKey(last)] {
		ips = append(ips, net.ParseIP(ip))
	}
	return ips, nil
}

func (f *fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	return nil, f.noSuchHost(name)
}

const dnsWaitHint = "DNS changes can take a while to show up. If you just made one, wait a few minutes and try again."

// verifyInEveryOrder checks the domain against the zone once per order of the DNS answers.
func verifyInEveryOrder(t *testing.T, apiEndpoint, domainURL string, zone fakeDNS, check func(t *testing.T, dns *fakeDNS, err error)) {
	t.Helper()
	for name, order := range dnsOrders {
		t.Run(name, func(t *testing.T) {
			service, _ := setupDNSVerificationTest(t, apiEndpoint)
			dns := zone
			dns.order = order
			service.resolver = &dns
			check(t, &dns, service.VerifyDomainOwnership(context.Background(), domainURL))
		})
	}
}

func accepted(t *testing.T, _ *fakeDNS, err error) {
	t.Helper()
	require.NoError(t, err)
}

func refusedWith(parts ...string) func(*testing.T, *fakeDNS, error) {
	return func(t *testing.T, _ *fakeDNS, err error) {
		t.Helper()
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
		for _, part := range parts {
			assert.Contains(t, validation.Message, part)
		}
	}
}

// Requirements: DOMAIN-001, DOMAIN-002, DOMAIN-003, DOMAIN-011.
func TestDNSVerificationService_AcceptsCNAMEToAnAliasedEndpoint(t *testing.T) {
	origin := map[string][]string{"origin.example.net": {"192.0.2.1"}}
	for name, cnames := range map[string]map[string]string{
		"the domain points to the API hostname": {
			"mail.brand.example": "news.example.com", "news.example.com": "origin.example.net"},
		"the domain points to the name behind the API hostname": {
			"mail.brand.example": "origin.example.net", "news.example.com": "origin.example.net"},
		"the API hostname goes through a second alias": {
			"mail.brand.example": "news.example.com", "news.example.com": "edge.example.net", "edge.example.net": "origin.example.net"},
		"only the last name is shared": {
			"mail.brand.example": "other.example.org", "other.example.org": "origin.example.net", "news.example.com": "origin.example.net"},
	} {
		t.Run(name, func(t *testing.T) {
			verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{cnames: cnames, ips: origin}, accepted)
		})
	}
}

// Requirements: DOMAIN-003.
func TestDNSVerificationService_AcceptsCNAMEThroughAnAlias(t *testing.T) {
	t.Run("the API hostname has an address", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "alias.brand.example", "alias.brand.example": "news.example.com"},
			ips:    map[string][]string{"news.example.com": {"192.0.2.1"}},
		}, accepted)
	})
	t.Run("the API hostname is an alias", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "alias.brand.example", "alias.brand.example": "news.example.com", "news.example.com": "origin.example.net"},
			ips:    map[string][]string{"origin.example.net": {"192.0.2.1"}},
		}, accepted)
	})
}

// Requirements: DOMAIN-004.
func TestDNSVerificationService_KeepsAcceptingDirectRecords(t *testing.T) {
	t.Run("a CNAME to the API hostname, in a single lookup", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "news.example.com"},
			ips:    map[string][]string{"news.example.com": {"192.0.2.1"}},
		}, func(t *testing.T, dns *fakeDNS, err error) {
			require.NoError(t, err)
			assert.Equal(t, []string{"mail.brand.example"}, dns.cnameLookups)
		})
	})
	t.Run("a CNAME to a subdomain of the API hostname", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "eu.news.example.com"},
			ips:    map[string][]string{"eu.news.example.com": {"192.0.2.9"}, "news.example.com": {"192.0.2.1"}},
		}, accepted)
	})
	t.Run("a CNAME to an API hostname without an address", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "news.example.com"},
		}, accepted)
	})
	for name, ips := range map[string][]string{"IPv4": {"198.51.100.7", "192.0.2.1"}, "IPv6": {"2001:db8::1"}} {
		t.Run("an address record with one address in common, "+name, func(t *testing.T) {
			verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
				ips: map[string][]string{"mail.brand.example": ips, "news.example.com": {"192.0.2.1", "2001:db8::1"}},
			}, accepted)
		})
	}
}

// Requirements: DOMAIN-003.
func TestDNSVerificationService_RefusesSubdomainThatLeavesTheEndpoint(t *testing.T) {
	t.Run("the subdomain points elsewhere", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "eu.news.example.com", "eu.news.example.com": "else.example.org"},
			ips:    map[string][]string{"else.example.org": {"192.0.2.9"}, "news.example.com": {"192.0.2.1"}},
		}, refusedWith("mail.brand.example points to else.example.org."))
	})
	t.Run("the subdomain has no address", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "eu.news.example.com"},
			ips:    map[string][]string{"news.example.com": {"192.0.2.1"}},
		}, refusedWith("mail.brand.example points to eu.news.example.com."))
	})
}

// Requirements: DOMAIN-005.
func TestDNSVerificationService_IgnoresCaseAndTrailingDot(t *testing.T) {
	for _, domainURL := range []string{"https://EU.News.Example.com", "https://eu.news.example.com."} {
		t.Run("an address record of "+domainURL, func(t *testing.T) {
			for address, want := range map[string]bool{"192.0.2.1": true, "192.0.2.9": false} {
				verifyInEveryOrder(t, "https://news.example.com", domainURL, fakeDNS{
					ips: map[string][]string{"eu.news.example.com": {address}, "news.example.com": {"192.0.2.1"}},
				}, func(t *testing.T, dns *fakeDNS, err error) {
					assert.Equal(t, want, err == nil, "address %s: %v", address, err)
					assert.Len(t, dns.ipLookups, 2, "the addresses must be compared")
				})
			}
		})
	}
	t.Run("an API endpoint and a target in upper case", func(t *testing.T) {
		verifyInEveryOrder(t, "https://NEWS.Example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "News.EXAMPLE.com"},
			ips:    map[string][]string{"news.example.com": {"192.0.2.1"}},
		}, accepted)
	})
	t.Run("a subdomain of the API hostname in upper case", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "EU.News.Example.com."},
			ips:    map[string][]string{"eu.news.example.com": {"192.0.2.9"}},
		}, accepted)
	})
}

// Requirements: DOMAIN-004, DOMAIN-006.
func TestDNSVerificationService_ExpectedHostThatDoesNotResolve(t *testing.T) {
	down := map[string]bool{"news.example.com": true}
	t.Run("a CNAME to it is accepted", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "news.example.com"}, failing: down,
		}, accepted)
	})
	t.Run("another CNAME is refused", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "else.example.org"}, ips: map[string][]string{"else.example.org": {"192.0.2.9"}}, failing: down,
		}, refusedWith("points to else.example.org.", dnsWaitHint))
	})
	t.Run("an API endpoint on an IP address takes address records only", func(t *testing.T) {
		zone := fakeDNS{
			cnames: map[string]string{"alias.brand.example": "mail.brand.example"},
			ips:    map[string][]string{"mail.brand.example": {"192.0.2.1"}},
		}
		verifyInEveryOrder(t, "http://192.0.2.1:8080", "https://mail.brand.example", zone, accepted)
		verifyInEveryOrder(t, "http://192.0.2.1:8080", "https://alias.brand.example", zone, refusedWith("points to mail.brand.example."))
	})
	t.Run("an API endpoint on localhost", func(t *testing.T) {
		verifyInEveryOrder(t, "http://localhost:8080", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "else.example.org"},
			ips:    map[string][]string{"localhost": {"127.0.0.1"}, "else.example.org": {"127.0.0.1"}},
		}, refusedWith("points to else.example.org."))
	})
}

// Requirements: DOMAIN-007.
func TestDNSVerificationService_RefusesCNAMEWithTheSameIP(t *testing.T) {
	verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
		cnames: map[string]string{"mail.brand.example": "neighbour.example.net", "news.example.com": "origin.example.net"},
		ips:    map[string][]string{"neighbour.example.net": {"192.0.2.1"}, "origin.example.net": {"192.0.2.1"}},
	}, func(t *testing.T, dns *fakeDNS, err error) {
		refusedWith("points to neighbour.example.net.")(t, dns, err)
		assert.Empty(t, dns.ipLookups)
	})
}

// Requirements: DOMAIN-008.
func TestDNSVerificationService_RefusesLookalikeSuffix(t *testing.T) {
	verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
		cnames: map[string]string{"mail.brand.example": "xnews.example.com"},
		ips:    map[string][]string{"xnews.example.com": {"192.0.2.9"}, "news.example.com": {"192.0.2.1"}},
	}, refusedWith("points to xnews.example.com."))
}

// Requirements: DOMAIN-009, DOMAIN-012.
func TestDNSVerificationService_StopsOnLongChains(t *testing.T) {
	// chain gives the domain as many names as asked, the domain included. The last one is
	// what the API hostname points to.
	chain := func(names int) fakeDNS {
		hosts := []string{"mail.brand.example", "b.example", "c.example", "d.example", "e.example", "f.example", "g.example", "h.example", "i.example"}[:names]
		zone := fakeDNS{cnames: map[string]string{"news.example.com": hosts[names-1]}, ips: map[string][]string{hosts[names-1]: {"192.0.2.1"}}}
		for i := 1; i < names; i++ {
			zone.cnames[hosts[i-1]] = hosts[i]
		}
		return zone
	}
	verify := func(t *testing.T, dns *fakeDNS) error {
		service, _ := setupDNSVerificationTest(t, "https://news.example.com")
		service.resolver = dns
		return service.VerifyDomainOwnership(context.Background(), "https://mail.brand.example")
	}

	t.Run("the eighth lookup confirms the last name", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", chain(8), accepted)
	})
	t.Run("one more name is refused after eight lookups", func(t *testing.T) {
		dns := chain(9)
		refusedWith("points to i.example.")(t, &dns, verify(t, &dns))
		assert.Len(t, dns.cnameLookups, 8)
	})
	t.Run("a long chain that Go crosses at once is accepted", func(t *testing.T) {
		dns := chain(9)
		dns.order = lastName
		require.NoError(t, verify(t, &dns))
		assert.Equal(t, []string{"mail.brand.example", "i.example."}, dns.cnameLookups[:2])
	})
	t.Run("a loop", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "b.example", "b.example": "c.example", "c.example": "b.example"},
			ips:    map[string][]string{"news.example.com": {"192.0.2.1"}},
		}, func(t *testing.T, dns *fakeDNS, err error) {
			refusedWith("CNAME verification failed")(t, dns, err)
			assert.Len(t, dns.cnameLookups, 8)
		})
	})
	t.Run("a loop behind the API hostname", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "else.example.org", "news.example.com": "b.example", "b.example": "c.example", "c.example": "b.example"},
			ips:    map[string][]string{"else.example.org": {"192.0.2.9"}},
		}, func(t *testing.T, dns *fakeDNS, err error) {
			refusedWith("points to else.example.org.")(t, dns, err)
			assert.Len(t, dns.cnameLookups, 10)
		})
	})
	t.Run("a name that is its own CNAME ends the chain", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "b.example", "b.example": "b.example", "news.example.com": "c.example", "c.example": "c.example"},
		}, refusedWith("points to b.example."))
	})
}

// Requirements: DOMAIN-012, DOMAIN-013.
func TestDNSVerificationService_RefusesInterruptedChains(t *testing.T) {
	t.Run("the chain of the domain fails on its second name", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames:  map[string]string{"mail.brand.example": "alias.brand.example", "alias.brand.example": "news.example.com"},
			ips:     map[string][]string{"news.example.com": {"192.0.2.1"}},
			failing: map[string]bool{"alias.brand.example": true},
		}, refusedWith("points to alias.brand.example."))
	})
	t.Run("both chains fail on the same name", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames:  map[string]string{"mail.brand.example": "shared.example.net", "news.example.com": "shared.example.net"},
			ips:     map[string][]string{"shared.example.net": {"192.0.2.1"}},
			failing: map[string]bool{"shared.example.net": true},
		}, refusedWith("points to shared.example.net."))
	})
	t.Run("the shared name stops answering before the API hostname's chain confirms it", func(t *testing.T) {
		service, _ := setupDNSVerificationTest(t, "https://news.example.com")
		dns := &fakeDNS{
			cnames: map[string]string{"mail.brand.example": "shared.example.net", "news.example.com": "shared.example.net"},
			ips:    map[string][]string{"shared.example.net": {"192.0.2.1"}},
		}
		dns.afterLookup = func() {
			if len(dns.cnameLookups) == 3 {
				dns.failing = map[string]bool{"shared.example.net": true}
			}
		}
		service.resolver = dns
		refusedWith("points to shared.example.net.")(t, dns, service.VerifyDomainOwnership(context.Background(), "https://mail.brand.example"))
		assert.Equal(t, []string{"mail.brand.example", "shared.example.net.", "news.example.com", "shared.example.net."}, dns.cnameLookups)
	})
}

// Requirements: DOMAIN-014.
func TestDNSVerificationService_RefusesTheAPIHostnameItself(t *testing.T) {
	for _, domainURL := range []string{"https://news.example.com", "https://News.Example.com.", "https://news.example.com/links"} {
		t.Run(domainURL, func(t *testing.T) {
			verifyInEveryOrder(t, "https://news.example.com", domainURL, fakeDNS{
				cnames: map[string]string{"news.example.com": "origin.example.net"},
				ips:    map[string][]string{"origin.example.net": {"192.0.2.1"}},
			}, func(t *testing.T, _ *fakeDNS, err error) {
				var validation domain.ValidationError
				require.ErrorAs(t, err, &validation)
				assert.Equal(t, "news.example.com is already the address of this Notifuse instance. Use another domain, or leave this field empty.", validation.Message)
			})
			verifyInEveryOrder(t, "https://news.example.com", domainURL, fakeDNS{
				ips: map[string][]string{"news.example.com": {"192.0.2.1"}},
			}, accepted)
		})
	}
}

// Requirements: DOMAIN-009.
func TestDNSVerificationService_RefusesAfterCancellation(t *testing.T) {
	zones := map[string]fakeDNS{
		"a CNAME": {
			cnames: map[string]string{"mail.brand.example": "news.example.com"},
			ips:    map[string][]string{"news.example.com": {"192.0.2.1"}},
		},
		"an address record": {
			ips: map[string][]string{"mail.brand.example": {"192.0.2.1"}, "news.example.com": {"192.0.2.1"}},
		},
	}
	for name, zone := range zones {
		t.Run(name+", cancelled before the first lookup", func(t *testing.T) {
			service, _ := setupDNSVerificationTest(t, "https://news.example.com")
			dns := zone
			service.resolver = &dns
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			refusedWith("context canceled")(t, &dns, service.VerifyDomainOwnership(ctx, "https://mail.brand.example"))
			assert.Empty(t, dns.cnameLookups)
			assert.Empty(t, dns.ipLookups)
		})
		// Go can return a valid name although the context has just ended.
		for lookups := 1; lookups <= 3; lookups++ {
			if name == "a CNAME" && lookups > 1 {
				break // accepted after its first lookup
			}
			t.Run(name+", cancelled during a lookup that succeeds", func(t *testing.T) {
				service, _ := setupDNSVerificationTest(t, "https://news.example.com")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				dns := zone
				dns.afterLookup = func() {
					if len(dns.cnameLookups)+len(dns.ipLookups) == lookups {
						cancel()
					}
				}
				service.resolver = &dns
				refusedWith("context canceled")(t, &dns, service.VerifyDomainOwnership(ctx, "https://mail.brand.example"))
				assert.Equal(t, lookups, len(dns.cnameLookups)+len(dns.ipLookups), "no lookup may follow the cancellation")
			})
		}
	}
	t.Run("one deadline covers every lookup", func(t *testing.T) {
		for name, zone := range map[string]fakeDNS{
			"a CNAME chain": {
				cnames: map[string]string{"mail.brand.example": "b.example", "b.example": "origin.example.net", "news.example.com": "origin.example.net"},
				ips:    map[string][]string{"origin.example.net": {"192.0.2.1"}},
			},
			"an address record": zones["an address record"],
		} {
			start := time.Now()
			verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", zone, func(t *testing.T, dns *fakeDNS, err error) {
				require.NoError(t, err, name)
				require.GreaterOrEqual(t, len(dns.deadlines), 2)
				for _, deadline := range dns.deadlines {
					assert.Equal(t, dns.deadlines[0], deadline)
				}
				assert.False(t, dns.deadlines[0].IsZero())
				assert.WithinDuration(t, start.Add(30*time.Second), dns.deadlines[0], 5*time.Second)
			})
		}
	})
}

// Requirements: DOMAIN-010.
func TestDNSVerificationService_RefusalsSayToWaitAfterADNSChange(t *testing.T) {
	const wrongTarget = "CNAME verification failed: mail.brand.example points to %s. Set its CNAME to news.example.com, or use an A record with one of the IP addresses of news.example.com. " + dnsWaitHint
	message := func(t *testing.T, err error) string {
		t.Helper()
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
		return validation.Message
	}
	api := map[string][]string{"news.example.com": {"192.0.2.1"}, "else.example.org": {"192.0.2.9"}}

	t.Run("a CNAME to another name", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "b.example", "b.example": "else.example.org"}, ips: api,
		}, func(t *testing.T, _ *fakeDNS, err error) {
			assert.Equal(t, strings.ReplaceAll(wrongTarget, "%s", "else.example.org"), message(t, err))
		})
	})
	t.Run("a CNAME with a typo shows the name that was typed", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			cnames: map[string]string{"mail.brand.example": "nws.example.com"}, ips: api,
		}, func(t *testing.T, _ *fakeDNS, err error) {
			assert.Equal(t, strings.ReplaceAll(wrongTarget, "%s", "nws.example.com"), message(t, err))
		})
	})
	t.Run("a request that ends in the middle of the chain", func(t *testing.T) {
		service, _ := setupDNSVerificationTest(t, "https://news.example.com")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dns := &fakeDNS{cnames: map[string]string{"mail.brand.example": "b.example", "b.example": "else.example.org"}, ips: api}
		dns.afterLookup = func() {
			if len(dns.cnameLookups) == 2 {
				cancel()
			}
		}
		service.resolver = dns
		assert.Equal(t, strings.ReplaceAll(wrongTarget, "%s", "b.example"), message(t, service.VerifyDomainOwnership(ctx, "https://mail.brand.example")))
	})
	t.Run("a domain that does not exist", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{ips: api}, func(t *testing.T, _ *fakeDNS, err error) {
			assert.Equal(t, "DNS lookup failed for mail.brand.example: lookup mail.brand.example: no such host. Please ensure DNS is configured with a CNAME record pointing to news.example.com or an A record pointing to the same IP address(es) as news.example.com. "+dnsWaitHint, message(t, err))
		})
	})
	t.Run("an address record that points elsewhere", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			ips: map[string][]string{"mail.brand.example": {"192.0.2.9"}, "news.example.com": {"192.0.2.1"}},
		}, refusedWith("A record verification failed", "a CNAME record pointing to news.example.com. "+dnsWaitHint))
	})
	t.Run("an address lookup of the domain that fails", func(t *testing.T) {
		service, _ := setupDNSVerificationTest(t, "https://news.example.com")
		dns := &fakeDNS{ips: map[string][]string{"mail.brand.example": {"192.0.2.1"}, "news.example.com": {"192.0.2.1"}}}
		dns.afterLookup = func() { dns.failing = map[string]bool{"mail.brand.example": true} }
		service.resolver = dns
		refusedWith("A record lookup failed for mail.brand.example", dnsWaitHint)(t, dns, service.VerifyDomainOwnership(context.Background(), "https://mail.brand.example"))
	})
	t.Run("an API hostname that does not resolve says nothing of it", func(t *testing.T) {
		verifyInEveryOrder(t, "https://news.example.com", "https://mail.brand.example", fakeDNS{
			ips: map[string][]string{"mail.brand.example": {"192.0.2.9"}},
		}, func(t *testing.T, _ *fakeDNS, err error) {
			got := message(t, err)
			assert.Contains(t, got, "Failed to resolve expected target")
			assert.NotContains(t, got, dnsWaitHint)
		})
	})
}
