package torrserver

import "time"

// Where the certificate TorrServer serves HTTPS with comes from.
const (
	CertNone       = "none"        // HTTPS is off, or no certificate yet
	CertSelfSigned = "self-signed" // made and renewed by TorrServer
	CertUploaded   = "uploaded"    // uploaded through /ssl/upload
	CertFromFiles  = "user"        // files on its machine, by path
)

// SSLStatus is TorrServer's HTTPS: the startup flags it runs with and the
// certificate in use (GET /ssl/status).
type SSLStatus struct {
	Enabled     bool   `json:"enabled"` // started with --ssl
	Port        string `json:"port"`
	HTTPPort    string `json:"http_port"`
	HTTPEnabled bool   `json:"http_enabled"`
	ForceHTTPS  bool   `json:"force_https"`
	HTTPMedia   bool   `json:"http_media"`
	ReadOnly    bool   `json:"read_only"` // --rdb: no changes
	// CertFromFlags: --sslcert/--sslkey set the certificate on every start,
	// so it cannot be changed through the API.
	CertFromFlags bool     `json:"cert_from_flags"`
	Cert          CertInfo `json:"cert"`
}

// CertInfo describes a certificate; it never carries the key.
type CertInfo struct {
	Source    string    `json:"source"`
	CertFile  string    `json:"cert_file"`
	KeyFile   string    `json:"key_file"`
	Subject   string    `json:"subject"`
	Issuer    string    `json:"issuer"`
	DNSNames  []string  `json:"dns_names"`
	IPs       []string  `json:"ips"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	// Trusted: its chain verifies against the TorrServer machine's root CAs.
	Trusted bool `json:"trusted"`
	// Error says why the pair does not load, when it does not.
	Error string `json:"error"`
}

// CertExpiryWarning is how long before it expires a certificate is flagged:
// Let's Encrypt renews 30 days ahead, so 14 days left means a renewal failed.
const CertExpiryWarning = 14 * 24 * time.Hour

// Expired reports whether the certificate has expired.
func (c CertInfo) Expired(now time.Time) bool {
	return !c.NotAfter.IsZero() && !now.Before(c.NotAfter)
}

// ExpiresSoon reports whether the certificate expires within CertExpiryWarning.
func (c CertInfo) ExpiresSoon(now time.Time) bool {
	return !c.NotAfter.IsZero() && !c.Expired(now) && c.NotAfter.Sub(now) < CertExpiryWarning
}

// DaysLeft is how many whole days the certificate stays valid (0 when expired).
func (c CertInfo) DaysLeft(now time.Time) int {
	if c.Expired(now) {
		return 0
	}
	return int(c.NotAfter.Sub(now) / (24 * time.Hour))
}
