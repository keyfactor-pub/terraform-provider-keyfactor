package keyfactor

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Orphan recovery for a CSR enrollment.
//
// A CSR enrollment that times out (or that a proxy answers with 502, 503 or 504) may still have been completed
// by Command, exactly like a PFX enrollment (see recoverOrphanedPFXEnrollment). Without recovery, Create fails,
// nothing reaches state, and the next apply enrolls the same CSR again: one more certificate on every retry.
//
// The search, the matching rules and the bounded retry are the PFX ones (locateOrphanForAdoption,
// findOrphanedCertificateMatch, locateOrphanedCertificate): subject, SANs, template or enrollment pattern,
// certificate authority, requester identity, and "issued after the request started". A CSR adds one rule, the
// strongest identity signal there is: the issued certificate must carry the public key of the CSR
// (SubjectPublicKeyInfo equality). That rule is in ADDITION to the others, never instead of one, so a candidate
// with the right key but, say, the wrong template is still rejected.
//
// A CSR has no private key to recover, so what is adopted is the certificate and its chain, downloaded from
// Command the way Read downloads them. The result is the same *api.EnrollResponse that a normal CSR enrollment
// returns, which enrollCSR turns into state with its one code path, so state after an adoption has every
// attribute a normal enrollment would have given it.

// orphanCSR is what the recovery takes from the CSR the timed-out request carried.
type orphanCSR struct {
	// Subject holds the subject attributes that can be compared: CommonName, and each of O, OU, L, ST and C that
	// the CSR gives exactly one value for. An attribute with several values is left out, because the comparison
	// against Command's rendering of the issued DN (one value per attribute) would be unreliable; the public key
	// check does not depend on it.
	Subject *api.CertificateSubject
	// SANs are the SANs the CSR itself carries (nil when there are none). IPv4 and IPv6 addresses are both put
	// in IP4, which is how orphanRecoverySANsMatch compares IP SANs, by type, not by family.
	SANs *api.SANs
	// PublicKeyInfo is the DER SubjectPublicKeyInfo of the CSR.
	PublicKeyInfo []byte
}

// parseCSRForOrphanRecovery reads the parts of a PEM CSR that identify the certificate Command would issue
// for it. The CSR's signature is not checked: only its subject, SANs and public key are used, as discriminators.
func parseCSRForOrphanRecovery(csrPEM string) (*orphanCSR, error) {
	block, _ := pem.Decode([]byte(normalizePEMLineEndings(csrPEM)))
	if block == nil || (block.Type != "CERTIFICATE REQUEST" && block.Type != "NEW CERTIFICATE REQUEST") {
		return nil, errors.New("the CSR is not a PEM CERTIFICATE REQUEST")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the CSR could not be parsed: %w", err)
	}
	if len(csr.RawSubjectPublicKeyInfo) == 0 {
		return nil, errors.New("the CSR has no public key")
	}

	one := func(values []string) string {
		if len(values) == 1 {
			return values[0]
		}
		return ""
	}
	subject := &api.CertificateSubject{
		SubjectCommonName:         csr.Subject.CommonName,
		SubjectOrganization:       one(csr.Subject.Organization),
		SubjectOrganizationalUnit: one(csr.Subject.OrganizationalUnit),
		SubjectLocality:           one(csr.Subject.Locality),
		SubjectState:              one(csr.Subject.Province),
		SubjectCountry:            one(csr.Subject.Country),
	}

	sans := &api.SANs{DNS: append([]string(nil), csr.DNSNames...)}
	for _, ip := range csr.IPAddresses {
		sans.IP4 = append(sans.IP4, ip.String())
	}
	for _, u := range csr.URIs {
		sans.URI = append(sans.URI, u.String())
	}
	if len(sans.DNS) == 0 && len(sans.IP4) == 0 && len(sans.URI) == 0 {
		sans = nil
	}
	return &orphanCSR{Subject: subject, SANs: sans, PublicKeyInfo: csr.RawSubjectPublicKeyInfo}, nil
}

// mergeOrphanSANs returns the SANs the issued certificate is expected to carry: those sent with the enrollment
// request plus those inside the CSR. Duplicates are dropped (DNS names and IP addresses compare in their
// canonical form), and nil is returned when there are none, so SANs are not a discriminator then.
func mergeOrphanSANs(sent, fromCSR *api.SANs) *api.SANs {
	merged := &api.SANs{}
	addUnique := func(dst *[]string, canon func(string) string, values ...string) {
		seen := map[string]bool{}
		for _, v := range *dst {
			seen[canon(v)] = true
		}
		for _, v := range values {
			if v == "" || seen[canon(v)] {
				continue
			}
			seen[canon(v)] = true
			*dst = append(*dst, v)
		}
	}
	exact := func(s string) string { return s }
	lower := strings.ToLower
	canonIP := func(s string) string {
		if ip := net.ParseIP(s); ip != nil {
			return ip.String()
		}
		return s
	}
	for _, s := range []*api.SANs{sent, fromCSR} {
		if s == nil {
			continue
		}
		addUnique(&merged.DNS, lower, s.DNS...)
		addUnique(&merged.IP4, canonIP, s.IP4...)
		addUnique(&merged.IP4, canonIP, s.IP6...)
		addUnique(&merged.URI, exact, s.URI...)
	}
	if len(merged.DNS) == 0 && len(merged.IP4) == 0 && len(merged.URI) == 0 {
		return nil
	}
	return merged
}

// orphanCandidateCert is a candidate certificate as downloaded from Command, kept so the adoption uses the
// content that the key comparison read.
type orphanCandidateCert struct {
	leafPEM    string
	chainPEM   string
	keyMatches bool
}

// csrOrphanKeyCheck is the PublicKeyCheck of a CSR enrollment: it downloads a candidate certificate from
// Command and compares its SubjectPublicKeyInfo with the CSR's. Certificates do not change, so each is
// downloaded once however many searches look at it.
type csrOrphanKeyCheck struct {
	ctx          context.Context
	client       *api.Client
	collectionID int
	wantKeyInfo  []byte
	byID         map[int]*orphanCandidateCert
}

func newCSROrphanKeyCheck(ctx context.Context, client *api.Client, collectionID int, keyInfo []byte) *csrOrphanKeyCheck {
	return &csrOrphanKeyCheck{
		ctx: ctx, client: client, collectionID: collectionID, wantKeyInfo: keyInfo,
		byID: map[int]*orphanCandidateCert{},
	}
}

// matches reports whether the candidate carries the CSR's public key. An error means the candidate could not be
// read, which is not an answer either way (see orphanRecoveryCriteria.PublicKeyCheck).
func (k *csrOrphanKeyCheck) matches(cert api.GetCertificateResponse) (bool, error) {
	if known, ok := k.byID[cert.Id]; ok {
		return known.keyMatches, nil
	}
	if k.client == nil {
		return false, errors.New("the Keyfactor Command client is not configured")
	}
	// Downloaded the way Read downloads (see downloadCertificateFromKeyfactorCommand and reselectLeafFromChain),
	// but through the client directly so a failure keeps its type: isTimeoutShapedError reads the status from
	// it, and a timeout while downloading is worth another attempt.
	leaf, chain, _, dErr := k.client.DownloadCertificate(cert.Id, "", "", "", k.collectionID, "P7B")
	if dErr != nil && leaf == nil && len(chain) == 0 {
		return false, fmt.Errorf("downloading certificate %d: %w", cert.Id, dErr)
	}
	var leafPEM string
	if leaf != nil {
		var encErr error
		if leafPEM, encErr = encodeCertificate(k.ctx, leaf, cert.Id); encErr != nil {
			leafPEM = ""
		}
	}
	chainPEM := encodeCertificateChain(k.ctx, chain, cert.Id)
	leafPEM, chainPEM = reselectLeafFromChain(k.ctx, leafPEM, chainPEM)

	leafCerts := parseAllCerts(leafPEM)
	if len(leafCerts) == 0 {
		return false, fmt.Errorf("certificate %d as downloaded has no readable leaf certificate", cert.Id)
	}
	found := &orphanCandidateCert{
		leafPEM:    leafPEM,
		chainPEM:   chainPEM,
		keyMatches: bytes.Equal(leafCerts[0].RawSubjectPublicKeyInfo, k.wantKeyInfo),
	}
	k.byID[cert.Id] = found
	if !found.keyMatches {
		tflog.Debug(
			k.ctx, fmt.Sprintf(
				"Orphan recovery candidate %d (CN '%s') carries a different public key than the CSR; rejecting it",
				cert.Id, cert.IssuedCN,
			),
		)
	}
	return found.keyMatches, nil
}

// enrollResponse builds what EnrollCSR would have returned for the matched certificate: the leaf first, then
// the rest of its chain, one PEM per element, with the identifiers Command holds for it.
func (k *csrOrphanKeyCheck) enrollResponse(match *api.GetCertificateResponse) (*api.EnrollResponse, error) {
	found, ok := k.byID[match.Id]
	if !ok || !found.keyMatches {
		// Unreachable while the key check is part of the criteria; adopting without it would defeat the check.
		return nil, fmt.Errorf("certificate %d was not confirmed to carry the CSR's public key", match.Id)
	}
	pems := []string{found.leafPEM}
	leafDER := parseAllCerts(found.leafPEM)[0].Raw
	for _, c := range parseAllCerts(found.chainPEM) {
		if bytes.Equal(c.Raw, leafDER) {
			continue
		}
		pems = append(pems, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})))
	}
	return &api.EnrollResponse{
		Certificates: pems,
		CertificateInformation: api.CertificateInformation{
			SerialNumber:       match.SerialNumber,
			IssuerDN:           match.IssuerDN,
			Thumbprint:         match.Thumbprint,
			KeyfactorID:        match.Id,
			KeyfactorRequestID: match.CertRequestId,
			Certificates:       pems,
			RequestDisposition: "ISSUED",
		},
	}, nil
}

// recoverOrphanedCSREnrollment is recoverOrphanedPFXEnrollment for a CSR: it searches Command (repeatedly, for a
// bounded time) for the one certificate that satisfies every discriminator in criteria AND carries the CSR's
// public key, and returns it as the response EnrollCSR would have given. A nil response comes with error
// diagnostics that say why nothing was adopted, including how long the search ran and how many attempts it made.
func recoverOrphanedCSREnrollment(
	ctx context.Context,
	client *api.Client,
	sdkClient *keyfactor.APIClient,
	criteria orphanRecoveryCriteria,
	csr *orphanCSR,
	collectionID int,
) (*api.EnrollResponse, diag.Diagnostics) {
	keyCheck := newCSROrphanKeyCheck(ctx, client, collectionID, csr.PublicKeyInfo)
	criteria.PublicKeyCheck = keyCheck.matches

	match, diags := locateOrphanForAdoption(
		ctx, client, orphanSearchByCommonName(sdkClient, criteria.CommonName), criteria,
	)
	if diags.HasError() {
		return nil, diags
	}
	resp, err := keyCheck.enrollResponse(match)
	if err != nil {
		diags.AddError("Could not safely recover from enrollment timeout", err.Error())
		return nil, diags
	}
	return resp, diags
}

// recoverTimedOutCSREnrollment is what enrollCSR calls when EnrollCSR failed in a timeout-shaped way (see
// isTimeoutShapedError). args are the arguments the request was sent with and enrollStartTime was taken just
// before it was sent. A nil response means nothing was adopted: the diagnostics hold the reason, and the caller
// still reports the original failure.
func recoverTimedOutCSREnrollment(
	ctx context.Context,
	client *api.Client,
	sdkClient *keyfactor.APIClient,
	args *api.EnrollCSRFctArgs,
	collectionID int,
	enrollStartTime time.Time,
) (*api.EnrollResponse, diag.Diagnostics) {
	diags := diag.Diagnostics{}
	csr, err := parseCSRForOrphanRecovery(args.CSR)
	if err == nil && csr.Subject.SubjectCommonName == "" {
		err = errors.New("the CSR has no common name, which the search for the certificate is keyed on")
	}
	if err != nil {
		tflog.Warn(ctx, "Orphan recovery was not attempted for the CSR enrollment: "+err.Error())
		diags.AddWarning(
			"Could not look for a certificate issued before the enrollment timed out",
			fmt.Sprintf(
				"The enrollment request timed out, but Keyfactor Command was not searched for the certificate it "+
					"may have issued: %s. Check Keyfactor Command before applying again.", err.Error(),
			),
		)
		return nil, diags
	}

	tflog.Warn(
		ctx, fmt.Sprintf(
			"CSR enrollment for '%s' returned a timeout-shaped error; attempting to recover a possibly-orphaned "+
				"certificate from Keyfactor Command before failing.", csr.Subject.SubjectCommonName,
		),
	)
	criteria := newOrphanRecoveryCriteria(
		ctx, client, orphanRecoveryRequest{
			Subject:              csr.Subject,
			SANs:                 mergeOrphanSANs(args.SANs, csr.SANs),
			Template:             args.Template,
			CertificateAuthority: args.CertificateAuthority,
			EnrollmentPatternId:  args.EnrollmentPatternId,
			EnrollStartTime:      enrollStartTime,
		},
	)
	resp, recoverDiags := recoverOrphanedCSREnrollment(ctx, client, sdkClient, criteria, csr, collectionID)
	diags.Append(recoverDiags...)
	if resp != nil {
		diags.AddWarning(
			"Adopted a possibly-orphaned certificate after an enrollment timeout",
			fmt.Sprintf(
				"CSR enrollment for CN '%s' returned a timeout or gateway error, but Keyfactor Command had already "+
					"issued certificate ID %d (subject %q) carrying the public key of this CSR and matching every "+
					"other available discriminator from this request (subject, SANs, template or enrollment "+
					"pattern, certificate authority, and requester identity where verifiable). Terraform is "+
					"adopting it into state instead of retrying enrollment, which would have created a duplicate. "+
					"This match is heuristic, not a direct observation of enrollment succeeding -- if this "+
					"certificate is unexpected, verify it in Keyfactor Command.",
				csr.Subject.SubjectCommonName, resp.CertificateInformation.KeyfactorID,
				formatCertificateSubjectDN(csr.Subject),
			),
		)
		tflog.Warn(
			ctx, fmt.Sprintf(
				"Recovered orphaned certificate %d (CN '%s') after a CSR enrollment timeout; adopting it instead of "+
					"retrying enrollment, which would have created a duplicate.",
				resp.CertificateInformation.KeyfactorID, csr.Subject.SubjectCommonName,
			),
		)
	}
	return resp, diags
}
