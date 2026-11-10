// onedrive_test.go — send-file payload laws.
package api

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseLinkScope(t *testing.T) {
	for in, want := range map[string]string{
		"org": "organization", "organization": "organization",
		"anon": "anonymous", "anonymous": "anonymous",
		"ORG": "organization",
	} {
		got := ParseLinkScope(in)
		if got == nil || string(*got) != want {
			t.Errorf("ParseLinkScope(%q) = %v, want %s", in, got, want)
		}
	}
	if ParseLinkScope("everyone") != nil {
		t.Error("ParseLinkScope(everyone) must be nil")
	}
}

func TestPermissionScopeFor(t *testing.T) {
	if PermissionScopeFor(ScopeAnonymous) != "Anyone" {
		t.Error("anon scope must map to Anyone (field-proven shape)")
	}
	if PermissionScopeFor(ScopeOrganization) != "Organization" {
		t.Error("org scope must map to Organization")
	}
}

func TestUploadFileName(t *testing.T) {
	if n, _ := UploadFileName("/tmp/some dir/ال تقرير.pdf"); n != "ال تقرير.pdf" {
		t.Errorf("unicode basename: %q", n)
	}
	if _, err := UploadFileName("/"); err == nil {
		t.Error("directory-only path must error")
	}
}

func TestEncodePathSegments(t *testing.T) {
	got := EncodePathSegments("Microsoft Teams Chat Files", "تقرير final.pdf")
	if !strings.Contains(got, "Microsoft%20Teams%20Chat%20Files") {
		t.Errorf("folder segment encoding: %q", got)
	}
	if strings.Contains(got, "/تقرير") {
		t.Errorf("arabic segment must be escaped: %q", got)
	}
}

func TestCaptionHTML(t *testing.T) {
	if CaptionHTML("") != "" {
		t.Error("no caption must produce empty content")
	}
	got := CaptionHTML(`<b>hi</b> & "bye"`)
	want := `<div><p>&lt;b&gt;hi&lt;/b&gt; &amp; &quot;bye&quot;</p></div>`
	if got != want {
		t.Errorf("CaptionHTML = %q, want %q", got, want)
	}
}

// syntheticJWT builds an unsigned JWT with the given claims (base64url
// segments) — routing-only decode, signature irrelevant.
func syntheticJWT(claims map[string]interface{}) string {
	mk := func(v interface{}) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return mk(map[string]string{"alg": "none"}) + "." + mk(claims) + "."
}

func TestPersonalSiteSlug(t *testing.T) {
	if got := PersonalSiteSlug("alex.one@contoso.com"); got != "alex_one_contoso_com" {
		t.Errorf("slug = %q", got)
	}
}

func TestDeriveOneDriveSite(t *testing.T) {
	tok := syntheticJWT(map[string]interface{}{
		"aud":         "https://contoso-my.sharepoint.com",
		"upn":         "alex.one@contoso.com",
		"unique_name": "ignored@x.com",
	})
	site, err := DeriveOneDriveSite(tok, "")
	if err != nil {
		t.Fatal(err)
	}
	if site.Host != "contoso-my.sharepoint.com" {
		t.Errorf("host: %q", site.Host)
	}
	if site.SiteURL != "https://contoso-my.sharepoint.com/personal/alex_one_contoso_com" {
		t.Errorf("siteUrl: %q", site.SiteURL)
	}
	if site.Base != site.SiteURL+"/" {
		t.Errorf("base: %q", site.Base)
	}

	// aud = app id → fallback host used.
	tok2 := syntheticJWT(map[string]interface{}{
		"aud": "33333333-3333-3333-3333-333333333333",
		"upn": "a.b@tenant.com",
	})
	site2, err := DeriveOneDriveSite(tok2, "TENANT-my.sharepoint.com")
	if err != nil {
		t.Fatal(err)
	}
	if site2.Host != "tenant-my.sharepoint.com" {
		t.Errorf("fallback host: %q", site2.Host)
	}

	// Non-OneDrive audience without fallback = error.
	if _, err := DeriveOneDriveSite(tok2, ""); err == nil {
		t.Error("non-OneDrive aud must error")
	}
	// No upn = error.
	tok3 := syntheticJWT(map[string]interface{}{"aud": "https://x-my.sharepoint.com"})
	if _, err := DeriveOneDriveSite(tok3, ""); err == nil {
		t.Error("missing upn must error")
	}
}

func TestObjectURLFor(t *testing.T) {
	got := ObjectURLFor("https://h-my.sharepoint.com/personal/x/", "a b.txt")
	want := "https://h-my.sharepoint.com/personal/x/Documents/Microsoft%20Teams%20Chat%20Files/a%20b.txt"
	if got != want {
		t.Errorf("ObjectURLFor = %q, want %q", got, want)
	}
}

func TestBuildFileObjectShape(t *testing.T) {
	obj := BuildFileObject(FileObjectInput{
		FileName:         "report.pdf",
		Base:             "https://h-my.sharepoint.com/personal/x/",
		ListItemUniqueID: "LIU1",
		ListID:           "LIST1",
		SiteID:           "SITE1",
		ShareURL:         "https://h-my.sharepoint.com/:u:/g/x",
		ShareID:          "SHARE1",
		Scope:            ScopeOrganization,
	})
	raw, _ := json.Marshal(obj)
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)

	// Field-proven shape: exact keys, exact nesting.
	for _, k := range []string{
		"itemid", "fileName", "fileType", "fileInfo", "fileChicletState",
		"@type", "version", "id", "baseUrl", "objectUrl", "openUrl",
		"type", "title", "state", "chicletBreadcrumbs", "providerData",
		"botFileProperties", "isUploadError", "progressComplete",
		"permissionScope", "filePreview", "sharepointIds", "publication", "site",
	} {
		if _, ok := m[k]; !ok {
			t.Errorf("file object missing key %q", k)
		}
	}
	if m["@type"] != "http://schema.skype.com/File" {
		t.Errorf("@type = %v", m["@type"])
	}
	if m["permissionScope"] != "Organization" {
		t.Errorf("permissionScope = %v", m["permissionScope"])
	}
	fi := m["fileInfo"].(map[string]interface{})
	if fi["shareUrl"] != "https://h-my.sharepoint.com/:u:/g/x" {
		t.Errorf("fileInfo.shareUrl = %v", fi["shareUrl"])
	}
	if fi["itemId"] != nil {
		t.Errorf("fileInfo.itemId must be null, got %v", fi["itemId"])
	}
	sid := m["sharepointIds"].(map[string]interface{})
	if sid["listItemUniqueId"] != "LIU1" || sid["siteUrl"] != nil || sid["driveId"] != nil {
		t.Errorf("sharepointIds = %v", sid)
	}
	if m["fileType"] != "pdf" || m["type"] != "pdf" {
		t.Errorf("fileType/type = %v/%v", m["fileType"], m["type"])
	}
	// Field ORDER matters for byte parity — pin the marshaled order.
	rawStr := string(raw)
	iItem := strings.Index(rawStr, `"itemid"`)
	iName := strings.Index(rawStr, `"fileName"`)
	if iItem < 0 || iName < 0 || iItem > iName {
		t.Errorf("field order broken: itemid must precede fileName in %s", rawStr)
	}
}

func TestBuildFileMessageBody(t *testing.T) {
	obj := BuildFileObject(FileObjectInput{
		FileName: "r.pdf", Base: "https://b/", ListItemUniqueID: "l",
		ListID: "li", SiteID: "si", ShareURL: "u", ShareID: "sh",
		Scope: ScopeAnonymous,
	})
	body := BuildFileMessageBody([]FileObject{obj}, "cap")
	if body.Content != `<div><p>cap</p></div>` {
		t.Errorf("caption content: %q", body.Content)
	}
	if body.Properties["files"] == "" || body.Properties["files"] == "[]" {
		t.Errorf("properties.files must carry the file object JSON: %q", body.Properties["files"])
	}
	if !strings.Contains(body.Properties["files"], `"@type":"http://schema.skype.com/File"`) {
		t.Errorf("files JSON must embed the file object: %q", body.Properties["files"])
	}
	if body.Properties["formatVariant"] != "TEAMS" || body.Properties["mentions"] != "[]" {
		t.Errorf("properties: %v", body.Properties)
	}
	raw, _ := json.Marshal(body)
	if !strings.Contains(string(raw), `"amsreferences":[]`) {
		t.Errorf("amsreferences must serialize as a present-but-empty array: %s", raw)
	}
}

func TestFileExtension(t *testing.T) {
	if FileExtension("A.PDF") != "pdf" {
		t.Error("extension must lowercase")
	}
	if FileExtension("noext") != "" {
		t.Error("no-extension file must return empty")
	}
	if FileExtension(".hidden") != "" {
		t.Error("dotfile must return empty")
	}
}

func TestTokenExpiryWithSyntheticJWT(t *testing.T) {
	// jwtClaims reads the payload (exp etc.); routing-only decode.
	exp := time.Now().Add(30 * time.Minute).Unix()
	tok := syntheticJWT(map[string]interface{}{"exp": float64(exp)})
	claims, err := jwtClaims(tok)
	if err != nil {
		t.Fatal(err)
	}
	if int64(claims["exp"].(float64)) != exp {
		t.Errorf("exp claim = %v, want %d", claims["exp"], exp)
	}
	if _, err := jwtClaims("not-a-jwt"); err == nil {
		t.Error("garbage token must fail decode")
	}
}
