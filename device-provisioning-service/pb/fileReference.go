package pb

import (
	"fmt"
	"strings"

	"github.com/plgd-dev/hub/v2/pkg/config/property/urischeme"
)

// FileReference is a field whose value is not inline data (data: URI) and
// would be read from the file system of the service.
type FileReference struct {
	Field string
	Path  string
}

func appendFileReference(refs []FileReference, field, value string) []FileReference {
	if value == "" || urischeme.URIScheme(value).IsData() {
		return refs
	}
	return append(refs, FileReference{Field: field, Path: value})
}

func (c *TlsConfig) appendFileReferences(refs []FileReference, prefix string) []FileReference {
	for i, ca := range c.GetCaPool() {
		refs = appendFileReference(refs, fmt.Sprintf("%vcaPool[%d]", prefix, i), ca)
	}
	refs = appendFileReference(refs, prefix+"cert", c.GetCert())
	return appendFileReference(refs, prefix+"key", c.GetKey())
}

// FileReferences returns all fields of the hub that reference a file instead of carrying data: URIs.
func (h *Hub) FileReferences() []FileReference {
	var refs []FileReference
	refs = h.GetCertificateAuthority().GetGrpc().GetTls().appendFileReferences(refs, "certificateAuthority.grpc.tls.")
	provider := h.GetAuthorization().GetProvider()
	refs = appendFileReference(refs, "authorization.provider.clientSecret", provider.GetClientSecret())
	return provider.GetHttp().GetTls().appendFileReferences(refs, "authorization.provider.http.tls.")
}

// FileReferences returns all fields of the enrollment group that reference a file instead of carrying data: URIs.
// FileReferenceFieldAttestationCertificateChain is the field of the attestation certificate chain of an enrollment group.
const FileReferenceFieldAttestationCertificateChain = "attestationMechanism.x509.certificateChain"

func (c *EnrollmentGroup) FileReferences() []FileReference {
	var refs []FileReference
	refs = appendFileReference(refs, FileReferenceFieldAttestationCertificateChain, c.GetAttestationMechanism().GetX509().GetCertificateChain())
	return appendFileReference(refs, "preSharedKey", c.GetPreSharedKey())
}

// ValidateNoFileReferences returns an error if any of the references is set.
// Values received through the API must be data: URIs, the service never reads files named by an API client.
func ValidateNoFileReferences(refs []FileReference) error {
	if len(refs) == 0 {
		return nil
	}
	fields := make([]string, 0, len(refs))
	for _, r := range refs {
		fields = append(fields, r.Field)
	}
	return fmt.Errorf("%v - only data URIs (data:...) are supported", strings.Join(fields, ","))
}
