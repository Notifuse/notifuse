package service

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
)

const (
	// dnsVerificationTimeout bounds a whole verification, every lookup included.
	dnsVerificationTimeout = 30 * time.Second
	// maxCNAMELookups bounds the lookups that follow one chain of CNAME records.
	maxCNAMELookups = 8
	// dnsPropagationHint ends the refusals that a recent DNS change can explain.
	dnsPropagationHint = "DNS changes can take a while to show up. If you just made one, wait a few minutes and try again."
)

// dnsResolver is the part of net.Resolver that the verification uses.
type dnsResolver interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// DNSVerificationService handles DNS verification for custom domains
type DNSVerificationService struct {
	logger         logger.Logger
	resolver       dnsResolver
	expectedTarget string // The CNAME target (e.g., "notifuse.com" or your main domain)
}

// NewDNSVerificationService creates a new DNS verification service
func NewDNSVerificationService(logger logger.Logger, expectedTarget string) *DNSVerificationService {
	return &DNSVerificationService{
		logger:         logger,
		resolver:       net.DefaultResolver,
		expectedTarget: expectedTarget,
	}
}

// extractHostname extracts the hostname from a URL string, or returns the string as-is if it's already a hostname
func extractHostname(target string) (string, error) {
	// Try to parse as URL first
	parsed, err := url.Parse(target)
	if err == nil && parsed.Hostname() != "" {
		return parsed.Hostname(), nil
	}
	// If parsing fails or no hostname found, assume it's already a hostname
	// Remove any trailing slashes or paths that might have been included
	hostname := strings.TrimSuffix(strings.TrimSpace(target), "/")
	hostname = strings.Split(hostname, "/")[0]
	hostname = strings.Split(hostname, "?")[0]
	return hostname, nil
}

// VerifyDomainOwnership checks that the DNS of the domain leads to this instance: a CNAME
// to the host of the API endpoint, to one of its subdomains or to the name that host is
// itself an alias of, or an address record with one of its IP addresses.
func (s *DNSVerificationService) VerifyDomainOwnership(ctx context.Context, domainURL string) error {
	// Extract hostname from custom_endpoint_url
	parsed, err := url.Parse(domainURL)
	if err != nil {
		return domain.ValidationError{Message: fmt.Sprintf("invalid domain URL: %v", err)}
	}

	hostname := parsed.Hostname()
	if hostname == "" {
		return domain.ValidationError{Message: "no hostname found in URL"}
	}

	// Extract hostname from expectedTarget (it might be a URL)
	expectedHost, err := extractHostname(s.expectedTarget)
	if err != nil {
		return domain.ValidationError{Message: fmt.Sprintf("invalid expected target: %v", err)}
	}
	expectedHost = strings.TrimSuffix(expectedHost, ".")

	s.logger.WithFields(map[string]interface{}{
		"hostname":      hostname,
		"expected_host": expectedHost,
	}).Debug("Verifying domain ownership")

	ctx, cancel := context.WithTimeout(ctx, dnsVerificationTimeout)
	defer cancel()

	first, err := s.lookupCNAME(ctx, hostname)
	if err != nil {
		return domain.ValidationError{
			Message: fmt.Sprintf("DNS lookup failed for %s: %v. Please ensure DNS is configured with a CNAME record pointing to %s or an A record pointing to the same IP address(es) as %s. %s",
				hostname, err, expectedHost, expectedHost, dnsPropagationHint),
		}
	}

	// A name that resolves to itself has no CNAME record: it has address records
	if trackingtoken.SameHostname(first, hostname) {
		return s.verifyARecord(ctx, hostname, expectedHost)
	}

	// Its last name is the instance's own by definition, which proves nothing of the domain
	if trackingtoken.SameHostname(hostname, expectedHost) {
		return domain.ValidationError{
			Message: fmt.Sprintf("%s is already the address of this Notifuse instance. Use another domain, or leave this field empty.", expectedHost),
		}
	}

	last, complete := s.followCNAME(ctx, first, 1, expectedHost)
	if !complete || !s.leadsToExpectedHost(ctx, last, expectedHost) {
		return domain.ValidationError{
			Message: fmt.Sprintf("CNAME verification failed: %s points to %s. Set its CNAME to %s, or use an A record with one of the IP addresses of %s. %s",
				hostname, strings.TrimSuffix(last, "."), expectedHost, expectedHost, dnsPropagationHint),
		}
	}

	s.logger.WithFields(map[string]interface{}{
		"hostname": hostname,
		"cname":    last,
	}).Info("Domain ownership verified successfully via CNAME")

	return nil
}

// lookupCNAME asks for the canonical name of a host. For an alias, Go returns either its
// next name or the last one of the chain, whichever answer comes first. It can also return
// a name after the context has ended, and that name is refused here.
func (s *DNSVerificationService) lookupCNAME(ctx context.Context, host string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name, err := s.resolver.LookupCNAME(ctx, host)
	if err != nil {
		return "", err
	}
	return name, ctx.Err()
}

// followCNAME follows the chain of CNAME records from name, after the given number of
// lookups already made on it, and reports whether the chain was followed to its end: a name
// that resolves to itself, or the name to stop at. Otherwise (a failed lookup, a loop, too
// many names) it returns the last name it reached, which says nothing of where the chain ends.
func (s *DNSVerificationService) followCNAME(ctx context.Context, name string, lookups int, stopAt string) (string, bool) {
	for ; !trackingtoken.SameHostname(name, stopAt); lookups++ {
		if lookups >= maxCNAMELookups {
			return name, false
		}
		next, err := s.lookupCNAME(ctx, name)
		if err != nil {
			return name, false
		}
		if trackingtoken.SameHostname(next, name) {
			return name, true
		}
		name = next
	}
	return name, true
}

// leadsToExpectedHost reports whether the last name of a domain's chain is the expected
// host, one of its subdomains, or the last name of the expected host's own chain. Equal IP
// addresses are not enough: unrelated sites share the address of a proxy.
func (s *DNSVerificationService) leadsToExpectedHost(ctx context.Context, last, expectedHost string) bool {
	if trackingtoken.SameHostname(last, expectedHost) ||
		strings.HasSuffix(strings.ToLower(strings.TrimSuffix(last, ".")), "."+strings.ToLower(expectedHost)) {
		return true
	}
	expectedLast, complete := s.followCNAME(ctx, expectedHost, 0, "")
	return complete && trackingtoken.SameHostname(last, expectedLast)
}

// lookupIP returns the IPv4 and IPv6 addresses of a host, and none once the context has ended.
func (s *DNSVerificationService) lookupIP(ctx context.Context, host string) ([]net.IP, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ips, err := s.resolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	return ips, ctx.Err()
}

// verifyARecord verifies domain ownership via A record by comparing IP addresses
func (s *DNSVerificationService) verifyARecord(ctx context.Context, hostname, expectedHost string) error {
	// Resolve expected target (API endpoint) to IP addresses
	expectedIPs, err := s.lookupIP(ctx, expectedHost)
	if err != nil {
		return domain.ValidationError{
			Message: fmt.Sprintf("Failed to resolve expected target %s: %v. Please ensure DNS is configured with a CNAME record pointing to %s or an A record pointing to the same IP address(es)",
				expectedHost, err, expectedHost),
		}
	}

	if len(expectedIPs) == 0 {
		return domain.ValidationError{
			Message: fmt.Sprintf("No IP addresses found for expected target %s. Please ensure DNS is configured with a CNAME record pointing to %s or an A record pointing to the same IP address(es)",
				expectedHost, expectedHost),
		}
	}

	// Look up A records for the custom domain
	hostnameIPs, err := s.lookupIP(ctx, hostname)
	if err != nil {
		return domain.ValidationError{
			Message: fmt.Sprintf("A record lookup failed for %s: %v. Please ensure DNS is configured with a CNAME record pointing to %s or an A record pointing to the same IP address(es) as %s. %s",
				hostname, err, expectedHost, expectedHost, dnsPropagationHint),
		}
	}

	if len(hostnameIPs) == 0 {
		return domain.ValidationError{
			Message: fmt.Sprintf("No A records found for %s. Please ensure DNS is configured with a CNAME record pointing to %s or an A record pointing to the same IP address(es) as %s. %s",
				hostname, expectedHost, expectedHost, dnsPropagationHint),
		}
	}

	// Compare IP addresses - check if at least one matches
	expectedIPMap := make(map[string]bool)
	for _, ip := range expectedIPs {
		// Normalize IP addresses to strings for comparison
		expectedIPMap[ip.String()] = true
	}

	for _, ip := range hostnameIPs {
		if expectedIPMap[ip.String()] {
			s.logger.WithFields(map[string]interface{}{
				"hostname": hostname,
				"ip":       ip.String(),
			}).Info("Domain ownership verified successfully via A record")
			return nil
		}
	}

	// No matching IP found
	return domain.ValidationError{
		Message: fmt.Sprintf("A record verification failed: %s points to IP address(es) %v, but expected it to point to the same IP address(es) as %s (%v). Alternatively, you can use a CNAME record pointing to %s. %s",
			hostname, hostnameIPs, expectedHost, expectedIPs, expectedHost, dnsPropagationHint),
	}
}

// VerifyTXTRecord verifies domain ownership via TXT record (alternative method)
// This is useful for apex domains that cannot use CNAME
func (s *DNSVerificationService) VerifyTXTRecord(ctx context.Context, domainURL, expectedToken string) error {
	parsed, err := url.Parse(domainURL)
	if err != nil {
		return domain.ValidationError{Message: fmt.Sprintf("invalid domain URL: %v", err)}
	}

	hostname := parsed.Hostname()
	if hostname == "" {
		return domain.ValidationError{Message: "no hostname found in URL"}
	}

	// Look up TXT records
	txtRecords, err := s.resolver.LookupTXT(ctx, hostname)
	if err != nil {
		return domain.ValidationError{Message: fmt.Sprintf("TXT lookup failed: %v", err)}
	}

	// Look for verification token
	expectedRecord := fmt.Sprintf("notifuse-verify=%s", expectedToken)
	for _, record := range txtRecords {
		if strings.TrimSpace(record) == expectedRecord {
			s.logger.WithFields(map[string]interface{}{
				"hostname": hostname,
				"token":    expectedToken,
			}).Info("Domain ownership verified via TXT record")
			return nil
		}
	}

	return domain.ValidationError{
		Message: fmt.Sprintf("TXT verification failed: no matching verification record found. Please add TXT record: %s", expectedRecord),
	}
}
