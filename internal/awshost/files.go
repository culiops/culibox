// Package awshost reads the host user's own AWS configuration: where the shared
// config files live and which profiles they define. It never executes anything
// a profile names and never reads the shared credentials file.
package awshost

import (
	"errors"
	"fmt"
	"os"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// SharedFiles is where the SDK reads the shared config and credentials files
// from when AWS_CONFIG_FILE / AWS_SHARED_CREDENTIALS_FILE are set; nil means the
// SDK's home-directory default. Mint and SourceKey both resolve their files
// through it, so they can never disagree about which profile they mean.
// (LoadSharedConfigProfile, unlike LoadDefaultConfig, ignores those variables
// unless the paths are passed explicitly.)
func SharedFiles() (cfgs, creds []string) {
	if v := os.Getenv("AWS_CONFIG_FILE"); v != "" {
		cfgs = []string{v}
	}
	if v := os.Getenv("AWS_SHARED_CREDENTIALS_FILE"); v != "" {
		creds = []string{v}
	}
	return cfgs, creds
}

// LoadOpts are the LoadDefaultConfig options that pin SharedFiles.
func LoadOpts() []func(*awsconfig.LoadOptions) error {
	cfgs, creds := SharedFiles()
	var opts []func(*awsconfig.LoadOptions) error
	if cfgs != nil {
		opts = append(opts, awsconfig.WithSharedConfigFiles(cfgs))
	}
	if creds != nil {
		opts = append(opts, awsconfig.WithSharedCredentialsFiles(creds))
	}
	return opts
}

// ProfileLoadOpts are the LoadDefaultConfig options that load one host profile in a region: the shared files
// (LoadOpts), the named profile, the region. It is the one load the broker's mint and the signer lookup of a denied
// check both make, so the identity a check names is the identity that was denied.
func ProfileLoadOpts(profile, region string) []func(*awsconfig.LoadOptions) error {
	return append(LoadOpts(), awsconfig.WithSharedConfigProfile(profile), awsconfig.WithRegion(region))
}

// ErrTooBig is CheckedSharedFiles' answer for a file over maxConfigBytes.
var ErrTooBig = errors.New("too big")

// CheckedSharedFiles is SharedFiles resolved to the paths that are safe to
// hand the SDK's shared-config loader (LoadSharedConfigProfile), which opens
// them with a plain open(2) and ignores its context: a FIFO with no writer
// there would block that open forever, and every reader of a profile with it
// (the apps scheduler's gate among them). Each path, the variable's or the
// SDK's default under the home folder, is opened without blocking and kept
// only as a regular file (OpenRegular, which follows a symlink as the SDK
// does) of at most maxConfigBytes; it is never read here. A file that is
// missing or cannot be opened (no permission) is left out, as the SDK's loader
// skips any file it cannot open. A file that is not regular or is too big is
// an error (ErrNotRegular, ErrTooBig). The lists are never nil: the SDK adds its default paths only to
// a nil list, and those would not have been checked.
//
// The SDK takes paths, not bytes, so it opens each path again after this
// check: a file swapped for a FIFO in between still blocks it. Only the host
// user (or root) can do that to their own AWS files.
func CheckedSharedFiles() (cfgs, creds []string, err error) {
	c, k := SharedFiles()
	if c == nil {
		c = []string{awsconfig.DefaultSharedConfigFilename()}
	}
	if k == nil {
		k = []string{awsconfig.DefaultSharedCredentialsFilename()}
	}
	if cfgs, err = checkFiles(c); err != nil {
		return nil, nil, err
	}
	if creds, err = checkFiles(k); err != nil {
		return nil, nil, err
	}
	return cfgs, creds, nil
}

func checkFiles(paths []string) ([]string, error) {
	out := []string{}
	for _, p := range paths {
		f, err := OpenRegular(p)
		if errors.Is(err, ErrNotRegular) {
			return nil, fmt.Errorf("the AWS file %s: %w", p, err)
		}
		if err != nil {
			// Missing, or not openable (EACCES: a root-owned credentials file):
			// the SDK's loader skips any file it cannot open and reads the rest,
			// so the check does too. Left out, it is never opened by the SDK.
			continue
		}
		fi, err := f.Stat()
		f.Close()
		if err != nil {
			continue
		}
		if fi.Size() > maxConfigBytes {
			return nil, fmt.Errorf("the AWS file %s: %w", p, ErrTooBig)
		}
		out = append(out, p)
	}
	return out, nil
}
