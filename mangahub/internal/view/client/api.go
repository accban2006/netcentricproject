package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"

	"mangahub/internal/model/protocol"
)

// doJSON sends in (if not nil) as JSON with the extra headers hdr and decodes
// a 2xx reply into out. Non-2xx replies become an error carrying the server's
// {"error": "..."} text.
func doJSON(ctx context.Context, client *http.Client, method, url string, hdr map[string]string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			return errors.New("server timed out")
		}
		return errors.New("server unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&e) != nil || e.Error == "" {
			return fmt.Errorf("request failed (HTTP %d)", resp.StatusCode)
		}
		return errors.New(e.Error)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("bad response from server: %w", err)
	}
	return nil
}

// authenticate logs in, registering the account first when register is true,
// and returns the JWT.
func authenticate(ctx context.Context, client *http.Client, serverURL, username, password string, register bool) (string, error) {
	creds := map[string]string{"username": username, "password": password}
	if register {
		var created struct{}
		if err := doJSON(ctx, client, http.MethodPost, serverURL+"/api/auth/register", nil, creds, &created); err != nil {
			return "", err
		}
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := doJSON(ctx, client, http.MethodPost, serverURL+"/api/auth/login", nil, creds, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("bad response from server: no token")
	}
	return out.Token, nil
}

// searchManga calls GET /api/manga?q=; an empty query lists the whole catalog.
func searchManga(ctx context.Context, client *http.Client, serverURL, query string) ([]protocol.Manga, error) {
	var out struct {
		Items []protocol.Manga `json:"items"`
	}
	err := doJSON(ctx, client, http.MethodGet, serverURL+"/api/manga?q="+url.QueryEscape(query), nil, nil, &out)
	return out.Items, err
}

// getManga calls GET /api/manga/:id.
func getManga(ctx context.Context, client *http.Client, serverURL, id string) (protocol.Manga, error) {
	var m protocol.Manga
	err := doJSON(ctx, client, http.MethodGet, serverURL+"/api/manga/"+url.PathEscape(id), nil, nil, &m)
	return m, err
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// getLibrary calls GET /api/library.
func getLibrary(ctx context.Context, client *http.Client, serverURL, token string) ([]protocol.LibraryEntry, error) {
	var out struct {
		Items []protocol.LibraryEntry `json:"items"`
	}
	err := doJSON(ctx, client, http.MethodGet, serverURL+"/api/library", bearer(token), nil, &out)
	return out.Items, err
}

// addToLibrary calls POST /api/library with status plan_to_read.
func addToLibrary(ctx context.Context, client *http.Client, serverURL, token, mangaID string) (protocol.LibraryEntry, error) {
	var e protocol.LibraryEntry
	in := map[string]string{"manga_id": mangaID, "status": protocol.StatusPlanToRead}
	err := doJSON(ctx, client, http.MethodPost, serverURL+"/api/library", bearer(token), in, &e)
	return e, err
}

// updateProgress calls PUT /api/library/:mangaId/progress. sessionID is this
// client's TCP session, so the server does not echo the event back to it.
func updateProgress(ctx context.Context, client *http.Client, serverURL, token, sessionID, mangaID string, chapter int, status string) (protocol.LibraryEntry, error) {
	hdr := bearer(token)
	if sessionID != "" {
		hdr["X-Session-ID"] = sessionID
	}
	in := map[string]any{"current_chapter": chapter, "status": status}
	var e protocol.LibraryEntry
	err := doJSON(ctx, client, http.MethodPut, serverURL+"/api/library/"+url.PathEscape(mangaID)+"/progress", hdr, in, &e)
	return e, err
}
