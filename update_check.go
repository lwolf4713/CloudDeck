package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const githubReleaseAPI = "https://api.github.com/repos/lwolf4713/CloudDeck/releases/latest"
const githubReleasePage = "https://github.com/lwolf4713/CloudDeck/releases"

type releaseInfo struct {
	Tag   string `json:"tag_name"`
	Page  string `json:"html_url"`
	Draft bool   `json:"draft"`
	Pre   bool   `json:"prerelease"`
}

func versionParts(v string) ([3]int, error) {
	var a [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(parts) < 2 || len(parts) > 3 {
		return a, errors.New("Invalid stable release version")
	}
	for i, p := range parts {
		n, e := strconv.Atoi(p)
		if e != nil || n < 0 || n > 99999 {
			return a, errors.New("Invalid stable release version")
		}
		a[i] = n
	}
	return a, nil
}
func newerVersion(current, remote string) (bool, error) {
	a, e := versionParts(current)
	if e != nil {
		return false, e
	}
	b, e := versionParts(remote)
	if e != nil {
		return false, e
	}
	for i := range a {
		if a[i] != b[i] {
			return b[i] > a[i], nil
		}
	}
	return false, nil
}
func safeUpdateURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" && !strings.EqualFold(u.Hostname(), "localhost") && len(raw) < 2048
}
func updateHTTPClient() *http.Client {
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupIPAddr(ctx, host)
		if e != nil {
			return nil, e
		}
		for _, v := range ips {
			ip := v.IP
			if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() || !ip.IsGlobalUnicast() {
				return nil, errors.New("Update endpoint is not public")
			}
		}
		for _, v := range ips {
			c, e := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(v.IP.String(), port))
			if e == nil {
				return c, nil
			}
		}
		return nil, errors.New("Could not connect to update endpoint")
	}}
	return &http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || !safeUpdateURL(r.URL.String()) {
			return errors.New("Unsafe update redirect")
		}
		return nil
	}}
}
func fetchRelease(ctx context.Context, client *http.Client, endpoint string) (releaseInfo, error) {
	var x releaseInfo
	if !safeUpdateURL(endpoint) {
		return x, errors.New("Update mirror must use a public HTTPS URL")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return x, e
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "CloudDeck/"+AppVersion)
	resp, e := client.Do(req)
	if e != nil {
		return x, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return x, fmt.Errorf("Update service returned HTTP %d", resp.StatusCode)
	}
	if e = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&x); e != nil {
		return x, e
	}
	if x.Draft || x.Pre {
		return x, errors.New("No stable release available")
	}
	if !safeUpdateURL(x.Page) {
		x.Page = githubReleasePage
	}
	return x, nil
}
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
	endpoint := githubReleaseAPI
	if st.UpdateSource == "mirror" {
		endpoint = st.UpdateMirror
	}
	c := updateHTTPClient()
	defer c.CloseIdleConnections()
	release, e := fetchRelease(r.Context(), c, endpoint)
	if e != nil {
		writeJSON(w, 502, map[string]string{"error": redactError(e)})
		return
	}
	newer, e := newerVersion(AppVersion, release.Tag)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	page := release.Page
	if st.UpdateSource != "mirror" {
		page = githubReleasePage
	}
	writeJSON(w, 200, map[string]any{"current": AppVersion, "latest": release.Tag, "available": newer, "url": page, "source": st.UpdateSource})
}
