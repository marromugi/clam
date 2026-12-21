// Package googlecloud lets a sandbox's agent call Google Cloud's APIs as the
// account of the gcloud on this machine, with a token that stays in the
// gateway VM and that the host renews.
package googlecloud

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// Account is a Google account and the project it works in, and where its
// access tokens come from.
type Account struct {
	Email, Project string
	// Token is a new access token of Email's.
	Token func(ctx context.Context) (string, error)
}

// Every gives this long between renewals. gcloud hands out a token that has
// at least 5 minutes left.
const Every = 2 * time.Minute

// every is how often Apply's keep renews: Every, but in tests.
var every = Every

// Gcloud is the account command, a gcloud, is logged in to, and its project.
func Gcloud(ctx context.Context, command string) (Account, error) {
	run := func(ctx context.Context, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var out, errOut bytes.Buffer
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.Stdout, cmd.Stderr = &out, &errOut
		if err := cmd.Run(); err != nil {
			if said := strings.TrimSpace(errOut.String()); said != "" {
				err = fmt.Errorf("%w: %.300s", err, said)
			}
			return "", fmt.Errorf("%s %s: %w", command, strings.Join(args, " "), err)
		}
		return strings.TrimSpace(out.String()), nil
	}
	a := Account{Token: func(ctx context.Context) (string, error) { return run(ctx, "auth", "print-access-token") }}
	var err error
	if a.Email, err = run(ctx, "config", "get", "account"); err != nil {
		return Account{}, err
	}
	// Google's addresses are the same in any case.
	a.Email = strings.ToLower(a.Email)
	if a.Project, err = run(ctx, "config", "get", "project"); err != nil {
		return Account{}, err
	}
	switch {
	case a.Email == "":
		return Account{}, fmt.Errorf("%s is logged in to no account: run gcloud auth login", command)
	case a.Project == "":
		return Account{}, fmt.Errorf("%s has no project: run gcloud config set project <id>", command)
	}
	return a, nil
}

// APIPattern is what an API is called in its host, <name>.googleapis.com.
const APIPattern = `^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`

var apiName = regexp.MustCompile(APIPattern)

// MakesSecrets are the APIs whose answers are credentials or secrets, which
// the agent would then have.
func MakesSecrets() []string {
	return []string{"iam", "iamcredentials", "oauth2", "secretmanager", "sts"}
}

// CheckAPIs reports the first of apis that Apply refuses.
func CheckAPIs(apis []string) error {
	if len(apis) == 0 {
		return errors.New("no APIs: name those the agent may call, as in \"storage\"")
	}
	for i, api := range apis {
		switch {
		case !apiName.MatchString(api):
			return fmt.Errorf("API %q: want the first part of its host, <name>.googleapis.com", api)
		case slices.Contains(MakesSecrets(), api):
			return fmt.Errorf("API %q: its answers are credentials or secrets, which the agent would have", api)
		case slices.Contains(apis[:i], api):
			return fmt.Errorf("API %q: named twice", api)
		}
	}
	return nil
}

// credentialName names api's token among a sandbox's credentials.
func credentialName(api string) string { return "clam-gcloud-" + api }

// Apply lets spec's agent call each of apis as a, starting with the token
// first, and renews it while the sandbox runs. The agent's Google tools find a
// at policy.GoogleCloudAddr, and are given stand-ins for its tokens.
func (a Account) Apply(spec *sandbox.Spec, apis []string, first string) error {
	if err := CheckAPIs(apis); err != nil {
		return err
	}
	for _, api := range apis {
		host := api + ".googleapis.com"
		cred := policy.Credential{Name: credentialName(api), Host: host, Kind: policy.Bearer}
		if err := spec.AddCredential(cred, first); err != nil {
			return err
		}
		spec.Allow(policy.Rule{Host: host, Methods: []string{"GET", "POST", "PUT", "PATCH", "DELETE"},
			PathPrefix: "/", Credential: cred.Name})
	}
	spec.GoogleCloud = &policy.GoogleCloud{Email: a.Email, Project: a.Project}
	spec.Keep = append(slices.Clip(spec.Keep), func(ctx context.Context, give func(context.Context, protocol.Secret) error) {
		a.renew(ctx, every, apis, give)
	})
	return nil
}

// renew gives each of apis' credentials a new token every period until ctx
// ends. A failure is told once, until a renewal works again.
func (a Account) renew(ctx context.Context, period time.Duration, apis []string, give func(context.Context, protocol.Secret) error) {
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(period):
		}
		err := func() error {
			token, err := a.Token(ctx)
			if err != nil {
				return err
			}
			for _, api := range apis {
				if err := give(ctx, protocol.Secret{Credential: credentialName(api), Value: token}); err != nil {
					return err
				}
			}
			return nil
		}()
		switch {
		case err != nil && !failing && ctx.Err() == nil:
			log.Printf("gcloud: renewing the token: %v", err)
			failing = true
		case err == nil:
			failing = false
		}
	}
}
