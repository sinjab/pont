// stream.go — meeting recordings + transcripts: the SharePoint/Stream
// API lane (shares resolution, transcript metadata, raw download).
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// DriveItemRef is a resolved drive + item pair.
type DriveItemRef struct {
	DriveID string
	ItemID  string
}

// ResolveDriveItem resolves a SharePoint sharing URL to drive/item ids
// via the shares API. The sharing token is "u!" + unpadded base64url of
// the file URL.
func ResolveDriveItem(ctx context.Context, c *Client, fileURL string) (*DriveItemRef, error) {
	share := "u!" + base64.RawURLEncoding.EncodeToString([]byte(fileURL))
	raw, err := c.Get(ctx, "/_api/v2.0/shares/"+share+"/driveItem", nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		ID              string `json:"id"`
		ParentReference struct {
			DriveID string `json:"driveId"`
		} `json:"parentReference"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data.ParentReference.DriveID == "" || data.ID == "" {
		return nil, fmt.Errorf("could not resolve recording file to a drive item")
	}
	return &DriveItemRef{DriveID: data.ParentReference.DriveID, ItemID: data.ID}, nil
}

// TranscriptMeta describes a recording's transcript.
type TranscriptMeta struct {
	TemporaryDownloadURL string
	DisplayName          string
	LanguageTag          string
}

// GetTranscriptMetadata fetches transcript metadata for a drive item.
// SharePoint Stream answers in a few shapes (expanded media object, a
// value collection, a single object) — all tolerated; nil when no
// transcript exists.
func GetTranscriptMetadata(ctx context.Context, c *Client, driveID, itemID string) (*TranscriptMeta, error) {
	q := url.Values{}
	q.Set("select", "media/transcripts")
	q.Set("$expand", "media/transcripts")
	raw, err := c.Get(ctx,
		"/_api/v2.1/drives/"+driveID+"/items/"+itemID+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		Media struct {
			Transcripts []struct {
				TemporaryDownloadURL string `json:"temporaryDownloadUrl"`
				DisplayName          string `json:"displayName"`
				LanguageTag          string `json:"languageTag"`
				IsDefault            bool   `json:"isDefault"`
			} `json:"transcripts"`
		} `json:"media"`
		Value []struct {
			TemporaryDownloadURL string `json:"temporaryDownloadUrl"`
			DisplayName          string `json:"displayName"`
			LanguageTag          string `json:"languageTag"`
			IsDefault            bool   `json:"isDefault"`
		} `json:"value"`
		TemporaryDownloadURL string `json:"temporaryDownloadUrl"`
		DisplayName          string `json:"displayName"`
		LanguageTag          string `json:"languageTag"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}

	type meta struct {
		url, name, lang string
	}
	var found *meta
	if len(data.Media.Transcripts) > 0 {
		t := data.Media.Transcripts[0]
		found = &meta{t.TemporaryDownloadURL, t.DisplayName, t.LanguageTag}
	} else if len(data.Value) > 0 {
		t := data.Value[0]
		for _, v := range data.Value {
			if v.IsDefault {
				t = v
				break
			}
		}
		found = &meta{t.TemporaryDownloadURL, t.DisplayName, t.LanguageTag}
	} else if data.TemporaryDownloadURL != "" {
		found = &meta{data.TemporaryDownloadURL, data.DisplayName, data.LanguageTag}
	}
	if found == nil || found.url == "" {
		return nil, nil
	}
	return &TranscriptMeta{
		TemporaryDownloadURL: found.url,
		DisplayName:          found.name,
		LanguageTag:          found.lang,
	}, nil
}

// DownloadTranscriptJSON downloads the raw transcript JSON (format=json
// appended with the right separator).
func DownloadTranscriptJSON(ctx context.Context, c *Client, temporaryDownloadURL string) ([]byte, error) {
	sep := "?"
	if strings.Contains(temporaryDownloadURL, "?") {
		sep = "&"
	}
	resp, err := c.Do(ctx, "GET", temporaryDownloadURL+sep+"format=json", nil, nil)
	if err != nil {
		return nil, err
	}
	if !resp.OK() {
		return nil, resp.Err()
	}
	return resp.Body, nil
}
