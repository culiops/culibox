package broker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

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
		return cacheRefusal(path, err)
	}
	f.Close()
	p := ssocreds.NewSSOTokenProvider(newClient(sc.SSOSession.SSORegion), path)
	if _, err := p.RetrieveBearerToken(ctx); err != nil {
		return fmt.Errorf("renew: %w", err)
	}
	return nil
}

// cacheRefusal says why the token cache at path was not handed to the SDK,
// naming what was found there (an Lstat after the refused open, for the
// words only: nothing is opened): nothing, a link, a pipe, a folder, another
// special file. Any other failure (no permission) is said as it is. err is
// wrapped either way.
func cacheRefusal(path string, err error) error {
	fi, lerr := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(lerr, fs.ErrNotExist):
		return fmt.Errorf("renew: there is no token cache (no sign-in to renew): %w", err)
	case lerr != nil:
		return fmt.Errorf("renew: the token cache cannot be read: %w", err)
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("renew: the token cache is a link, not a file, and is not followed: %w", err)
	case fi.Mode()&fs.ModeNamedPipe != 0:
		return fmt.Errorf("renew: the token cache is a pipe, not a file: %w", err)
	case fi.IsDir():
		return fmt.Errorf("renew: the token cache is a folder, not a file: %w", err)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("renew: the token cache is a special file, not a regular file: %w", err)
	}
	return fmt.Errorf("renew: the token cache cannot be read: %w", err)
}
