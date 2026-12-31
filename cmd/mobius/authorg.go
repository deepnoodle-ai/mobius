package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/deepnoodle-ai/mobius/internal/authstore"
	"github.com/deepnoodle-ai/mobius/mobius"
)

// currentOrgPath reads the organization a credential is signed in to. It is
// also the credential check: every role can call it.
const currentOrgPath = "/v1/orgs/current"

// orgProbe is the server's answer to "which organization is this credential
// for?".
type orgProbe struct {
	Status  int
	OrgID   string
	OrgName string
	// Limited is set when the server knows the credential but does not let it
	// read the organization, as for a coding agent's own token.
	Limited bool
}

// probeCurrentOrg asks the server at apiURL which organization apiKey is for.
// The error covers only a request that got no answer.
func probeCurrentOrg(ctx context.Context, apiURL, apiKey string, timeout time.Duration) (orgProbe, error) {
	var out orgProbe
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiURL, "/")+currentOrgPath, nil)
	if err != nil {
		return out, err
	}
	req.Header.Set(mobius.ClientHeader, cliClientHeader())
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	out.Status = resp.StatusCode
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK:
		var org struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &org); err == nil {
			out.OrgID, out.OrgName = printable(org.ID), printable(org.Name)
		}
	case http.StatusForbidden:
		out.Limited = refusedByScope(body)
	}
	return out, nil
}

// printable drops control characters, which could drive the terminal the value
// is printed to.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// refusedByScope tells a working credential that may not call one operation
// from a credential that is not accepted at all, such as a disabled person's.
// Both answer 403.
func refusedByScope(body []byte) bool {
	var refusal struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Permission string `json:"permission"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		return false
	}
	code := refusal.Error.Code
	// An agent token's refusal has the general code `forbidden`, so only its
	// message tells it from a disabled person's.
	if strings.HasSuffix(refusal.Error.Message, "access token cannot call this operation.") {
		return true
	}
	return code == "token_scope" || code == "project_token" ||
		strings.HasSuffix(code, "_route_forbidden") || refusal.Error.Details.Permission != ""
}

// orgLabel names an organization with its ID, or with whichever is known.
func orgLabel(name, id string) string {
	if name != "" && id != "" {
		return fmt.Sprintf("%s (%s)", name, id)
	}
	return firstNonEmpty(name, id)
}

// fillProfileOrgs looks up the organization of each profile that was saved
// without one, all at once, and saves what it finds. A profile whose server
// does not answer keeps a blank organization.
func fillProfileOrgs(ctx context.Context, store *authstore.Store) {
	type found struct {
		profile string
		probe   orgProbe
	}
	results := make(chan found, len(store.Profiles))
	var wg sync.WaitGroup
	for name, p := range store.Profiles {
		if p.OrgName != "" || p.Token == "" || p.APIURL == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			probe, err := probeCurrentOrg(ctx, p.APIURL, p.RequestToken(), 3*time.Second)
			if err == nil && probe.OrgID != "" {
				results <- found{profile: name, probe: probe}
			}
		}()
	}
	wg.Wait()
	close(results)
	for r := range results {
		p := store.Profiles[r.profile]
		p.OrgID, p.OrgName = r.probe.OrgID, r.probe.OrgName
		store.Profiles[r.profile] = p
		// The list still shows the name if it cannot be saved.
		_ = authstore.SetProfileOrg(r.profile, p.Token, p.OrgID, p.OrgName)
	}
}
