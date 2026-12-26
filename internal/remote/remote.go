// Package remote is what the commands of this module share about blobs that are not
// on disk: the s3://id/key names, and the credentials file whose profiles say what
// store and what bucket each id stands for.
package remote

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/pablo-botella/mskblob/msks3"
)

// Scheme is what tells a blob in an S3-compatible store, s3://id/key, from one on
// disk. The id is not the bucket: it names a profile of the credentials file, which
// says what store and what bucket it stands for today.
const Scheme = "s3://"

// EnvCredentials is the variable that says where the credentials file is, when a
// command is not told.
const EnvCredentials = "MSKBLOB_CREDENTIALS"

// IsRemote tells an s3://id/key name from a file on disk.
func IsRemote(name string) bool { return strings.HasPrefix(name, Scheme) }

// Profile is one entry of the credentials file, a JSON object of them by id:
// everything there is to know about a store, so that the names of blobs say none of
// it. A profile without keys is for public objects: its requests go unsigned.
//
// Each key may be given in one of four ways: as it is, in base64, or by the name of
// the environment variable holding it, either way.
type Profile struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"` // empty = called like the profile
	PathStyle bool   `json:"path_style"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`

	AccessKeyB64    string `json:"access_key_b64"`
	AccessKeyEnv    string `json:"access_key_env"`
	AccessKeyEnvB64 string `json:"access_key_env_b64"`
	SecretKeyB64    string `json:"secret_key_b64"`
	SecretKeyEnv    string `json:"secret_key_env"`
	SecretKeyEnvB64 string `json:"secret_key_env_b64"`
}

// resolveKeys leaves in AccessKey and SecretKey the keys the profile gives, however
// it gives them.
func (p *Profile) resolveKeys() error {
	var err error
	if p.AccessKey, err = resolveKey("access_key", p.AccessKey, p.AccessKeyB64, p.AccessKeyEnv, p.AccessKeyEnvB64); err != nil {
		return err
	}
	p.SecretKey, err = resolveKey("secret_key", p.SecretKey, p.SecretKeyB64, p.SecretKeyEnv, p.SecretKeyEnvB64)
	return err
}

// resolveKey returns the value of one key from the only one of its four fields that
// may be set, or "" when none is. What it complains about is named, never shown.
func resolveKey(field, plain, b64, env, envB64 string) (string, error) {
	given := 0
	for _, s := range []string{plain, b64, env, envB64} {
		if s != "" {
			given++
		}
	}
	if given > 1 {
		return "", fmt.Errorf("%s is given more than once: use one of %[1]s, %[1]s_b64, %[1]s_env and %[1]s_env_b64", field)
	}
	value, from, encoded := plain, field, false
	switch {
	case b64 != "":
		value, from, encoded = b64, field+"_b64", true
	case env != "" || envB64 != "":
		name := env + envB64 // only one is set
		value, from, encoded = strings.TrimSpace(os.Getenv(name)), "environment variable "+name, envB64 != ""
		if value == "" { // not to be taken for a profile without keys
			return "", fmt.Errorf("%s: %s is not set", field, from)
		}
	}
	if !encoded {
		return value, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return "", fmt.Errorf("%s: %s is not valid base64", field, from)
	}
	// The newline `echo key | base64` encodes along is not part of the key.
	if value = strings.TrimRight(string(raw), "\r\n"); value == "" {
		return "", fmt.Errorf("%s: %s is empty once decoded", field, from)
	}
	return value, nil
}

// OpenObject opens the object an s3://id/key name stands for.
func OpenObject(name, credentials string) (*msks3.Object, error) {
	cfg, bucket, key, err := Locate(name, credentials)
	if err != nil {
		return nil, err
	}
	return msks3.Open(cfg, bucket, key)
}

// Locate takes an s3://id/key name apart and finds the store and the bucket its id
// stands for.
func Locate(name, credentials string) (cfg msks3.Config, bucket, key string, err error) {
	// The key is taken as written, with no decoding.
	id, key, _ := strings.Cut(strings.TrimPrefix(name, Scheme), "/")
	if id == "" || key == "" {
		return cfg, "", "", fmt.Errorf("%q is not s3://id/key", name)
	}
	p, err := LoadProfile(credentials, id)
	if err != nil {
		return cfg, "", "", err
	}
	if bucket = p.Bucket; bucket == "" {
		bucket = id
	}
	return msks3.Config{
		Endpoint:  p.Endpoint,
		Region:    p.Region,
		PathStyle: p.PathStyle,
		AccessKey: p.AccessKey,
		SecretKey: p.SecretKey,
	}, bucket, key, nil
}

// LoadProfile reads the profile an id names in the credentials file.
func LoadProfile(file, id string) (Profile, error) {
	var p Profile
	if file == "" {
		file = os.Getenv(EnvCredentials)
	}
	if file == "" {
		return p, fmt.Errorf("s3://%s is a profile of the credentials file, and there is none: give -credentials <file> or set %s", id, EnvCredentials)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return p, fmt.Errorf("cannot read the credentials file: %w", err)
	}
	var all map[string]Profile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelt key would otherwise read as "no key"
	if err := dec.Decode(&all); err != nil {
		return p, fmt.Errorf("credentials file %q: %w", file, err)
	}
	p, ok := all[id]
	if !ok {
		return p, fmt.Errorf("credentials file %q has no profile %q", file, id)
	}
	if err := p.resolveKeys(); err != nil {
		return p, fmt.Errorf("credentials file %q, profile %q: %w", file, id, err)
	}
	return p, nil
}

// Secret returns a secret that a JSON file may give in one of four fields: as it is,
// in base64, or by the name of the environment variable holding it, either way. It
// is how the keys of a profile are given, for whatever else is given the same way.
// What it complains about is named by field, never shown.
func Secret(field, plain, b64, env, envB64 string) (string, error) {
	return resolveKey(field, plain, b64, env, envB64)
}
