package flows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// address tidies the address of a company's Jira or Bitbucket. People paste
// what they see in the browser, so anything after the start page is cut.
func address(raw, example string, pages ...string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("the address should look like %s", example)
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()))) {
		return "", errors.New("the address must start with https, or the token would travel unprotected")
	}
	path := u.Path
	for _, cut := range pages {
		if i := strings.Index(path, cut); i >= 0 {
			path = path[:i]
		}
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimRight(path, "/"), nil
}

func remove(file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

type restError struct {
	status int
	msg    string
}

func (e *restError) Error() string { return e.msg }

// rest calls one of the services Devtil is connected to. Without a user the
// secret is a token of its own; with one it is their password or token.
func rest(ctx context.Context, service, method, target, user, secret string, in, out any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.SetBasicAuth(user, secret)
	} else {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	// a redirect is a sign-in page or another host; neither gets the token
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "certificate") {
			return nil, fmt.Errorf("%s's certificate is not trusted on this computer. If your company signs its own, its root certificate has to be installed in the system (%w)", service, err)
		}
		return nil, fmt.Errorf("%s could not be reached. Are you on the company network? (%w)", service, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("%s stopped answering: %w", service, err)
	}
	fail := func(msg string) (http.Header, error) {
		if why := bbReason(raw); why != "" {
			msg += ": " + why
		}
		return nil, &restError{res.StatusCode, msg}
	}
	switch {
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return fail(service + " sent Devtil to another page instead of answering. Either the address is not quite right, or a company sign-in page stands in front of it")
	case res.StatusCode == http.StatusUnauthorized:
		return fail(service + " refused the sign-in: check the user name and token")
	case res.StatusCode == http.StatusForbidden:
		return fail(service + " does not allow this account to do that")
	case res.StatusCode == http.StatusNotFound:
		return fail(service + " has nothing there, or this account may not see it")
	case res.StatusCode < 200 || res.StatusCode > 299:
		return fail(service + " answered " + res.Status)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("%s's answer could not be read: is the address right?", service)
		}
	}
	return res.Header, nil
}
