package broker

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
)

// RenewSSO refreshes the cached SSO access token of the host profile (through
// its source profile when it assumes a role) with the refresh token the AWS
// CLI cached at sign-in: the SDK's own SSO token provider asks IAM Identity
// Center's OIDC service for a new token and rewrites the cache file. It is the
// refresh the SDK does by itself on the next use, run ahead of a scheduled app
// run. An AWS call, but not a paid API. A token that is still good is left
// alone. Only a session profile (sso_session) can be refreshed; any other,
// or one without refresh material, is an error (the person signs in again).
func RenewSSO(ctx context.Context, profile string) error {
	return renewSSO(ctx, profile, func(region string) ssocreds.CreateTokenAPIClient {
		return ssooidc.New(ssooidc.Options{Region: region})
	})
}

// renewSSO is RenewSSO with the OIDC client made by newClient (a fake in tests).
func renewSSO(ctx context.Context, profile string, newClient func(region string) ssocreds.CreateTokenAPIClient) error {
	sc, err := loadProfile(ctx, profile)
	if err != nil {
		return fmt.Errorf("renew: reading the host's AWS config: %w", err)
	}
	for depth := 0; sc.Source != nil && depth < maxSourceDepth; depth++ {
		sc = *sc.Source
	}
	if sc.Source != nil || sc.SSOSessionName == "" || sc.SSOSession == nil || sc.SSOSession.SSORegion == "" {
		return errors.New("renew: not an IAM Identity Center session profile, it cannot be refreshed")
	}
	path, err := ssocreds.StandardCachedTokenFilepath(sc.SSOSession.Name)
	if err != nil {
		return fmt.Errorf("renew: %w", err)
	}
	// The SDK reads the file with os.ReadFile: it blocks on a FIFO and ignores
	// the context. Only a regular file, not a link, goes to it.
	f, err := openCacheFile(path, true)
	if err != nil {
		return fmt.Errorf("renew: the token cache is not a regular file: %w", err)
	}
	f.Close()
	p := ssocreds.NewSSOTokenProvider(newClient(sc.SSOSession.SSORegion), path)
	if _, err := p.RetrieveBearerToken(ctx); err != nil {
		return fmt.Errorf("renew: %w", err)
	}
	return nil
}
