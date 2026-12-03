package peer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// PathIdentify is the one endpoint that answers without a token: who is
// listening, and which protocol it speaks.
//
// It exists because pairing starts before trust does. The guest has to reach the
// host once to read the certificate it will pin, and it cannot present a token it
// does not have yet. What the body says is not believed — the fingerprint the
// guest keeps is computed from the certificate it saw — and the endpoint carries
// no model list, so an unpaired machine learns a name, a version and a port.
const PathIdentify = "/peer/v1/identify"

// Remote is what a probe found: an instance's identity, and the certificate it
// presented as this machine computed it.
type Remote struct {
	Address     string `json:"address"`
	Fingerprint string `json:"fingerprint"`
	Wire        int    `json:"wire"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
}

// Address normalises what a user typed into the URL a peer is dialled at.
//
// HTTPS is forced rather than defaulted: an address typed as http:// is a
// mistake, and quietly accepting it would send prompts and the token in the
// clear. A missing port becomes the default, because a person types the host
// they can see and the port is a number nobody memorises.
func Address(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	parsed.Scheme = "https"
	if parsed.Port() == "" {
		parsed.Host = net.JoinHostPort(parsed.Hostname(), fmt.Sprint(DefaultPort))
	}
	parsed.Path, parsed.RawQuery, parsed.Fragment, parsed.User = "", "", "", nil
	return strings.TrimRight(parsed.String(), "/")
}

// Identify dials a peer and reports what it says about itself.
func Identify(ctx context.Context, address string) (Remote, error) {
	base := Address(address)
	if base == "" {
		return Remote{}, fmt.Errorf("that is not an address a peer can be reached at")
	}
	var fingerprint string
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13,
		// Nothing is trusted yet; the certificate is only *read* here. The value
		// this records is what the user is shown and what is pinned afterwards.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errPin
			}
			cert, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
			fingerprint = hex.EncodeToString(sum[:])
			return nil
		},
	}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+PathIdentify, nil)
	if err != nil {
		return Remote{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Remote{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Remote{}, fmt.Errorf("the peer answered %s", resp.Status)
	}
	var info Info
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
		return Remote{}, fmt.Errorf("the answer is not a KiChat peer: %w", err)
	}
	if info.Wire != Wire {
		return Remote{}, fmt.Errorf("that instance speaks peer protocol %d, this app speaks %d", info.Wire, Wire)
	}
	return Remote{
		Address:     base,
		Fingerprint: fingerprint,
		Wire:        info.Wire,
		ID:          info.ID,
		Name:        info.Name,
		Version:     info.Version,
	}, nil
}

// Pair redeems a code over a connection pinned to the fingerprint the user
// confirmed on both screens.
//
// The pin is the confirmed value, not a freshly probed one: a second probe would
// be asking the same network the same question, and the whole point of the
// comparison is that the answer came from a person looking at two screens.
func Pair(ctx context.Context, address, code, fingerprint, id, name string) (PairResponse, error) {
	var out PairResponse
	body, err := json.Marshal(PairRequest{Wire: Wire, Code: strings.TrimSpace(code), PeerID: id, PeerName: name})
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Address(address)+PathPair, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := pinnedClient(fingerprint).Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var payload struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &payload)
		message := strings.TrimSpace(payload.Error)
		if message == "" {
			message = strings.TrimSpace(string(raw))
		}
		if message == "" {
			message = resp.Status
		}
		return out, fmt.Errorf("%s", message)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("the pairing answer could not be read: %w", err)
	}
	if out.Token == "" {
		return out, fmt.Errorf("the peer issued no token")
	}
	return out, nil
}
