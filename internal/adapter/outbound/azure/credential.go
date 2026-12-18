// Package azure is the outbound adapter that implements port.AzureSource over the
// Azure Resource Manager REST APIs: the Resource Graph (ARG) inventory firehose
// and the subscription enumeration used for the scope-coverage check. It depends
// on azidentity solely to mint the service-principal token (cert auth preferred);
// it issues no resource-SDK or `az` CLI calls.
package azure

import (
	"context"
	"fmt"
	"os"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

// armScope is the OAuth2 scope for Azure Resource Manager. Every ARM data plane
// (ARG, subscriptions, cost) accepts a token issued for this scope.
const armScope = "https://management.azure.com/.default"

// TokenProvider mints bearer tokens for ARM requests. Defined as an interface so
// the HTTP clients can be unit-tested against a fixture credential without a live
// Entra ID round-trip.
type TokenProvider interface {
	GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error)
}

// CredentialConfig carries the resolved service-principal identity. Exactly one
// of CertificatePath or ClientSecret must be set; the certificate path is
// preferred.
type CredentialConfig struct {
	TenantID        string
	ClientID        string
	CertificatePath string
	ClientSecret    string
}

// NewCredential resolves a service-principal credential in precedence order:
// certificate first (no long-lived shared secret), client secret second. There is
// deliberately no fallback to a developer's CLI login — an unattended crawler must
// run as its own auditable identity.
func NewCredential(cfg CredentialConfig) (TokenProvider, error) {
	if cfg.TenantID == "" || cfg.ClientID == "" {
		return nil, fmt.Errorf("credential requires tenant_id and client_id")
	}

	if cfg.CertificatePath != "" {
		cred, err := certificateCredential(cfg)
		if err != nil {
			return nil, err
		}
		return cred, nil
	}

	if cfg.ClientSecret != "" {
		cred, err := azidentity.NewClientSecretCredential(cfg.TenantID, cfg.ClientID, cfg.ClientSecret, nil)
		if err != nil {
			return nil, fmt.Errorf("creating client-secret credential: %w", err)
		}
		return cred, nil
	}

	return nil, fmt.Errorf("no service-principal credential configured: set a certificate path or client secret")
}

// certificateCredential loads a PEM (cert + unencrypted key) and builds a
// certificate credential. ParseCertificates accepts PEM or PKCS#12; a nil
// password means the key is not encrypted, which is how the local R&D PEM is
// shaped.
func certificateCredential(cfg CredentialConfig) (TokenProvider, error) {
	pemData, err := os.ReadFile(cfg.CertificatePath)
	if err != nil {
		return nil, fmt.Errorf("reading certificate %s: %w", cfg.CertificatePath, err)
	}

	certs, key, err := azidentity.ParseCertificates(pemData, nil)
	if err != nil {
		return nil, fmt.Errorf("parsing certificate %s: %w", cfg.CertificatePath, err)
	}

	cred, err := azidentity.NewClientCertificateCredential(cfg.TenantID, cfg.ClientID, certs, key, nil)
	if err != nil {
		return nil, fmt.Errorf("creating certificate credential: %w", err)
	}
	return cred, nil
}

// bearerToken acquires an ARM-scoped access token from the provider.
func bearerToken(ctx context.Context, tp TokenProvider) (string, error) {
	tok, err := tp.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armScope}})
	if err != nil {
		return "", fmt.Errorf("acquiring ARM token: %w", err)
	}
	return tok.Token, nil
}
