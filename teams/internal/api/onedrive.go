// onedrive.go — send-file: upload to the sender's OneDrive (the exact
// folder Teams itself uses), mint a share link, and post the
// file-card message. The file object shape is field-proven against the
// real client — keep the field set and order exact (port of the fork's
// upload.ts).
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// ChatFilesFolder is the OneDrive folder Teams uses for chat files.
const ChatFilesFolder = "Microsoft Teams Chat Files"

// MaxSimpleUploadBytes caps the single-PUT upload (OneDrive limit).
const MaxSimpleUploadBytes = 250 * 1024 * 1024

// LinkScope is a share-link scope.
type LinkScope string

// Link scopes.
const (
	ScopeOrganization LinkScope = "organization"
	ScopeAnonymous    LinkScope = "anonymous"
)

// ParseLinkScope maps org/organization/anon/anonymous (nil on miss).
func ParseLinkScope(v string) *LinkScope {
	switch strings.ToLower(v) {
	case "organization", "org":
		s := ScopeOrganization
		return &s
	case "anonymous", "anon":
		s := ScopeAnonymous
		return &s
	}
	return nil
}

// PermissionScopeFor maps a link scope to the file object's
// permissionScope value ("Anyone" = the field-proven anon shape).
func PermissionScopeFor(s LinkScope) string {
	if s == ScopeAnonymous {
		return "Anyone"
	}
	return "Organization"
}

// UploadFileName derives the upload name (basename; error when empty).
func UploadFileName(p string) (string, error) {
	name := path.Base(p)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", fmt.Errorf("invalid file name: '%s'", p)
	}
	return name, nil
}

// FileExtension returns the lowercased extension without the dot.
func FileExtension(name string) string {
	dot := strings.LastIndex(name, ".")
	if dot > 0 {
		return strings.ToLower(name[dot+1:])
	}
	return ""
}

// EncodePathSegments URL-encodes each path segment on its own
// (survives Unicode / Arabic file names).
func EncodePathSegments(segments ...string) string {
	enc := make([]string, len(segments))
	for i, s := range segments {
		enc[i] = url.PathEscape(s)
	}
	return strings.Join(enc, "/")
}

// CaptionHTML wraps an optional caption, HTML-escaped, in
// <div><p>…</p></div>; empty string when no caption (fork captionHtml).
func CaptionHTML(caption string) string {
	if caption == "" {
		return ""
	}
	return "<div><p>" + EscapeHTML(caption) + "</p></div>"
}

// OneDriveSite is the sender's personal site derived from a SharePoint
// token's claims.
type OneDriveSite struct {
	Host    string // "<tenant>-my.sharepoint.com"
	SiteURL string // "https://<host>/personal/<slug>"
	Base    string // SiteURL + "/"
}

var oneDriveHostRe = regexp.MustCompile(`^[a-z0-9-]+-my\.sharepoint\.com$`)

// PersonalSiteSlug maps a UPN to the personal-site slug:
// a.b@tenant.com → a_b_tenant_com.
func PersonalSiteSlug(upn string) string {
	lower := strings.ToLower(upn)
	out := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, lower)
	return out
}

// DeriveOneDriveSite derives the site from the SharePoint token: the
// aud claim names the host (falling back to the capture host when aud
// is an app id), upn/unique_name gives the slug.
func DeriveOneDriveSite(token, fallbackHost string) (*OneDriveSite, error) {
	claims, err := jwtClaims(token)
	if err != nil {
		return nil, fmt.Errorf("SharePoint token is not a decodable JWT")
	}
	aud, _ := claims["aud"].(string)
	host := ""
	if u, err := url.Parse(aud); err == nil && u.Host != "" {
		host = strings.ToLower(u.Host)
	} else {
		host = strings.ToLower(fallbackHost)
	}
	if !oneDriveHostRe.MatchString(host) {
		return nil, fmt.Errorf(
			"SharePoint token audience '%s' is not a OneDrive host (<tenant>-my.sharepoint.com)",
			aud)
	}
	upn, _ := claims["upn"].(string)
	if upn == "" {
		upn, _ = claims["unique_name"].(string)
	}
	if !strings.Contains(upn, "@") {
		return nil, fmt.Errorf("SharePoint token carries no upn/unique_name claim")
	}
	siteURL := "https://" + host + "/personal/" + PersonalSiteSlug(upn)
	return &OneDriveSite{Host: host, SiteURL: siteURL, Base: siteURL + "/"}, nil
}

// jwtClaims decodes a JWT's payload (no verification — routing only).
func jwtClaims(token string) (map[string]interface{}, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("not a JWT")
	}
	payload := parts[1]
	if m := len(payload) % 4; m != 0 {
		payload += strings.Repeat("=", 4-m)
	}
	decoded, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	var claims map[string]interface{}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

var spHTTPClient = &http.Client{Timeout: 300 * time.Second}

func defaultHTTPClient() *http.Client { return spHTTPClient }

// FileObjectInput feeds BuildFileObject.
type FileObjectInput struct {
	FileName         string // server-returned (final) name
	Base             string
	ListItemUniqueID string
	ListID           string
	SiteID           string
	ShareURL         string
	ShareID          string
	Scope            LinkScope
}

// ObjectURLFor builds the file's object URL inside the chat-files
// folder.
func ObjectURLFor(base, fileName string) string {
	return base + "Documents/" + EncodePathSegments(ChatFilesFolder, fileName)
}

// FileObject is the properties.files[] entry — exact field set and
// order the Teams client sends (json marshaling preserves struct field
// order, which matters for byte-parity of the payload).
type FileObject struct {
	ItemID             string             `json:"itemid"`
	FileName           string             `json:"fileName"`
	FileType           string             `json:"fileType"`
	FileInfo           FileInfo           `json:"fileInfo"`
	FileChicletState   ChicletState       `json:"fileChicletState"`
	AtType             string             `json:"@type"`
	Version            int                `json:"version"`
	ID                 string             `json:"id"`
	BaseURL            string             `json:"baseUrl"`
	ObjectURL          string             `json:"objectUrl"`
	OpenURL            *string            `json:"openUrl"`
	Type               string             `json:"type"`
	Title              string             `json:"title"`
	State              string             `json:"state"`
	ChicletBreadcrumbs *string            `json:"chicletBreadcrumbs"`
	ProviderData       string             `json:"providerData"`
	BotFileProperties  struct{}           `json:"botFileProperties"`
	IsUploadError      *string            `json:"isUploadError"`
	ProgressComplete   *string            `json:"progressComplete"`
	PermissionScope    string             `json:"permissionScope"`
	FilePreview        FilePreview        `json:"filePreview"`
	SharepointIDs      SharepointIDsInObj `json:"sharepointIds"`
	Publication        *string            `json:"publication"`
	Site               *string            `json:"site"`
}

// FileInfo is the file card's fileInfo block.
type FileInfo struct {
	ItemID            *string `json:"itemId"`
	FileURL           string  `json:"fileUrl"`
	SiteURL           string  `json:"siteUrl"`
	ServerRelativeURL string  `json:"serverRelativeUrl"`
	ShareURL          string  `json:"shareUrl"`
	ShareID           string  `json:"shareId"`
}

// ChicletState marks the card as an active p2p upload.
type ChicletState struct {
	ServiceName string `json:"serviceName"`
	State       string `json:"state"`
}

// FilePreview carries the (empty) preview block.
type FilePreview struct {
	PreviewURL    string `json:"previewUrl"`
	PreviewHeight int    `json:"previewHeight"`
	PreviewWidth  int    `json:"previewWidth"`
}

// SharepointIDsInObj is the id block inside the file object.
type SharepointIDsInObj struct {
	ListID           string  `json:"listId"`
	ListItemUniqueID string  `json:"listItemUniqueId"`
	SiteID           string  `json:"siteId"`
	SiteURL          *string `json:"siteUrl"`
	WebID            *string `json:"webId"`
	DriveID          *string `json:"driveId"`
}

// BuildFileObject assembles the properties.files[] entry.
func BuildFileObject(f FileObjectInput) FileObject {
	objectURL := ObjectURLFor(f.Base, f.FileName)
	ext := FileExtension(f.FileName)
	return FileObject{
		ItemID:   f.ListItemUniqueID,
		FileName: f.FileName,
		FileType: ext,
		FileInfo: FileInfo{
			FileURL:  objectURL,
			SiteURL:  f.Base,
			ShareURL: f.ShareURL,
			ShareID:  f.ShareID,
		},
		FileChicletState: ChicletState{ServiceName: "p2p", State: "active"},
		AtType:           "http://schema.skype.com/File",
		Version:          2,
		ID:               f.ListItemUniqueID,
		BaseURL:          f.Base,
		ObjectURL:        objectURL,
		Type:             ext,
		Title:            f.FileName,
		State:            "active",
		ProviderData:     "",
		PermissionScope:  PermissionScopeFor(f.Scope),
		SharepointIDs: SharepointIDsInObj{
			ListID:           f.ListID,
			ListItemUniqueID: f.ListItemUniqueID,
			SiteID:           f.SiteID,
		},
	}
}

// BuildFileMessageBody builds the file-card message (files is a
// JSON-STRING inside properties, exactly as stored).
func BuildFileMessageBody(files []FileObject, caption string) MessageBody {
	filesJSON, _ := json.Marshal(files)
	return BuildMessageBody(CaptionHTML(caption), true, AMSRefList(), map[string]string{
		"mentions":      "[]",
		"cards":         "[]",
		"links":         "[]",
		"files":         string(filesJSON),
		"formatVariant": "TEAMS",
	})
}

// SharePointFetch issues an authenticated /_api/ call.
func SharePointFetch(ctx context.Context, token, method, url string, body []byte, headers map[string]string) (json.RawMessage, error) {
	hdrs := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	}
	for k, v := range headers {
		hdrs[k] = v
	}
	resp, err := doHTTP(ctx, defaultHTTPClient(), method, url, body, hdrs)
	if err != nil {
		return nil, err
	}
	if !resp.OK() {
		return nil, resp.Err()
	}
	return json.RawMessage(resp.Body), nil
}

// UploadedItem is the drive item the upload returned.
type UploadedItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UploadToChatFiles PUTs the bytes into Microsoft Teams Chat Files
// (conflictBehavior=rename — the server-returned name is authoritative).
func UploadToChatFiles(ctx context.Context, site *OneDriveSite, token, fileName string, data []byte) (*UploadedItem, error) {
	pathEnc := EncodePathSegments(ChatFilesFolder, fileName)
	u := site.SiteURL + "/_api/v2.1/drive/root:/" + pathEnc +
		":/content?@name.conflictBehavior=rename"
	raw, err := SharePointFetch(ctx, token, http.MethodPut, u, data,
		map[string]string{"Content-Type": "application/octet-stream"})
	if err != nil {
		return nil, fmt.Errorf("%s (derived OneDrive site: %s)", err, site.SiteURL)
	}
	var item UploadedItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, fmt.Errorf("upload response carried no item id")
	}
	if item.Name == "" {
		item.Name = fileName
	}
	return &item, nil
}

// SharePointIDs is the item's sharepointIds triple.
type SharePointIDs struct {
	ListItemUniqueID string
	SiteID           string
	ListID           string
}

// GetItemSharePointIDs fetches the ids needed by the file object.
func GetItemSharePointIDs(ctx context.Context, site *OneDriveSite, token, itemID string) (*SharePointIDs, error) {
	raw, err := SharePointFetch(ctx, token, http.MethodGet,
		site.SiteURL+"/_api/v2.1/drive/items/"+itemID+"?select=id,sharepointIds", nil, nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		SharePointIDs struct {
			ListItemUniqueID string `json:"listItemUniqueId"`
			SiteID           string `json:"siteId"`
			ListID           string `json:"listId"`
		} `json:"sharepointIds"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	out := &SharePointIDs{
		ListItemUniqueID: res.SharePointIDs.ListItemUniqueID,
		SiteID:           res.SharePointIDs.SiteID,
		ListID:           res.SharePointIDs.ListID,
	}
	if out.ListItemUniqueID == "" || out.SiteID == "" || out.ListID == "" {
		return nil, fmt.Errorf("item response is missing sharepointIds")
	}
	return out, nil
}

// ShareLink is the created sharing link.
type ShareLink struct {
	WebURL string
	ID     string
}

// CreateShareLink mints a view link for the item.
func CreateShareLink(ctx context.Context, site *OneDriveSite, token, itemID string, scope LinkScope) (*ShareLink, error) {
	body, _ := json.Marshal(map[string]string{"type": "view", "scope": string(scope)})
	raw, err := SharePointFetch(ctx, token, http.MethodPost,
		site.SiteURL+"/_api/v2.1/drive/items/"+itemID+"/microsoft.graph.createLink",
		body, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return nil, err
	}
	var res struct {
		ID   string `json:"id"`
		Link struct {
			WebURL string `json:"webUrl"`
		} `json:"link"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	if res.Link.WebURL == "" || res.ID == "" {
		return nil, fmt.Errorf("createLink response is missing link.webUrl or id")
	}
	return &ShareLink{WebURL: res.Link.WebURL, ID: res.ID}, nil
}

// Stage names for the staged send (receipts on partial failure).
const (
	StageUpload  = "upload"
	StageIDs     = "ids"
	StageLink    = "link"
	StageMessage = "message"
)

// StageReceipt records one completed stage.
type StageReceipt struct {
	Stage   string
	Receipt string
}

// StageError marks the failing stage plus the stages that already
// succeeded (partial-failure reporting).
type StageError struct {
	Stage     string
	Completed []StageReceipt
	Err       error
}

func (e *StageError) Error() string { return e.Err.Error() }

// SendFileResult is the full receipt.
type SendFileResult struct {
	FileName string
	ItemID   string
	ShareURL string
	Arrival  string
	Receipts []StageReceipt
}

// SendFile runs the staged chain: upload → ids → link → message.
func SendFile(ctx context.Context, chat *Client, conversationID string,
	site *OneDriveSite, token, fileName string, data []byte,
	scope LinkScope, caption string, onStage func(StageReceipt)) (*SendFileResult, error) {

	var receipts []StageReceipt
	run := func(stage string, fn func() (string, error)) error {
		receipt, err := fn()
		if err != nil {
			return &StageError{Stage: stage, Completed: receipts, Err: err}
		}
		receipts = append(receipts, StageReceipt{Stage: stage, Receipt: receipt})
		onStage(StageReceipt{Stage: stage, Receipt: receipt})
		return nil
	}

	var uploaded *UploadedItem
	if err := run(StageUpload, func() (string, error) {
		var err error
		uploaded, err = UploadToChatFiles(ctx, site, token, fileName, data)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s (item %s) at %s", uploaded.Name, uploaded.ID,
			ObjectURLFor(site.Base, uploaded.Name)), nil
	}); err != nil {
		return nil, err
	}

	var ids *SharePointIDs
	if err := run(StageIDs, func() (string, error) {
		var err error
		ids, err = GetItemSharePointIDs(ctx, site, token, uploaded.ID)
		if err != nil {
			return "", err
		}
		return "listItemUniqueId " + ids.ListItemUniqueID, nil
	}); err != nil {
		return nil, err
	}

	var link *ShareLink
	if err := run(StageLink, func() (string, error) {
		var err error
		link, err = CreateShareLink(ctx, site, token, uploaded.ID, scope)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s (shareId %s, scope %s)", link.WebURL, link.ID, scope), nil
	}); err != nil {
		return nil, err
	}

	var posted *PostResult
	if err := run(StageMessage, func() (string, error) {
		body := BuildFileMessageBody([]FileObject{BuildFileObject(FileObjectInput{
			FileName:         uploaded.Name,
			Base:             site.Base,
			ListItemUniqueID: ids.ListItemUniqueID,
			ListID:           ids.ListID,
			SiteID:           ids.SiteID,
			ShareURL:         link.WebURL,
			ShareID:          link.ID,
			Scope:            scope,
		})}, caption)
		var err error
		posted, err = PostMessage(ctx, chat, conversationID, body)
		if err != nil {
			return "", err
		}
		return "arrival " + posted.Arrival(), nil
	}); err != nil {
		return nil, err
	}

	return &SendFileResult{
		FileName: uploaded.Name,
		ItemID:   uploaded.ID,
		ShareURL: link.WebURL,
		Arrival:  posted.Arrival(),
		Receipts: receipts,
	}, nil
}
