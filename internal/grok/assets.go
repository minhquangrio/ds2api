package grok

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/url"
	"path"
	"regexp"
	"strings"

	"context"
)

var extToMIME = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".webp": "image/webp",
	".gif":  "image/gif",
	".mp4":  "video/mp4",
	".webm": "video/webm",
}

var dataURIWhiteSpaceRe = regexp.MustCompile(`\s+`)

// ResolveDownloadURL normalizes a Grok asset path or URL into (fullURL, origin, referer).
func ResolveDownloadURL(rawPath string) (string, string, string) {
	trimmed := strings.TrimSpace(rawPath)
	if parsed, err := url.Parse(trimmed); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		origin := parsed.Scheme + "://" + parsed.Host
		return trimmed, origin, origin + "/"
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return AssetsCDN + trimmed, AssetsCDN, AssetsCDN + "/"
}

// InferContentType guesses MIME type from a URL's file extension.
func InferContentType(rawURL string) string {
	u, err := url.Parse(rawURL)
	ext := ""
	if err == nil {
		ext = strings.ToLower(path.Ext(u.Path))
	} else {
		ext = strings.ToLower(path.Ext(rawURL))
	}
	if m, ok := extToMIME[ext]; ok {
		return m
	}
	if ext != "" {
		if m := mime.TypeByExtension(ext); m != "" {
			return strings.Split(m, ";")[0]
		}
	}
	return ""
}

// ResolveAssetReference builds the canonical assets.grok.com content URL for an uploaded asset.
func ResolveAssetReference(userID, fileID, fileURI string) string {
	if strings.TrimSpace(fileURI) != "" {
		u, _, _ := ResolveDownloadURL(fileURI)
		return u
	}
	if strings.TrimSpace(fileID) != "" && strings.TrimSpace(userID) != "" {
		return fmt.Sprintf("%s/users/%s/%s/content", AssetsCDN, userID, fileID)
	}
	return ""
}

// ParseDataURI splits a base64 data URI into filename, raw base64 payload, and MIME type.
func ParseDataURI(dataURI string) (filename, b64, mimeType string, err error) {
	if !strings.HasPrefix(dataURI, "data:") {
		return "", "", "", errors.New("file input must be a URL or data URI")
	}
	idx := strings.IndexByte(dataURI, ',')
	if idx < 0 {
		return "", "", "", errors.New("malformed data URI: missing comma")
	}
	header := dataURI[5:idx]
	payload := dataURIWhiteSpaceRe.ReplaceAllString(dataURI[idx+1:], "")
	if !strings.Contains(strings.ToLower(header), ";base64") {
		return "", "", "", errors.New("data URI must be base64-encoded")
	}
	if payload == "" {
		return "", "", "", errors.New("data URI has empty payload")
	}
	mimeType = strings.TrimSpace(strings.SplitN(header, ";", 2)[0])
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	ext := "bin"
	if slash := strings.IndexByte(mimeType, '/'); slash >= 0 && slash+1 < len(mimeType) {
		ext = mimeType[slash+1:]
	}
	return "file." + ext, payload, mimeType, nil
}

// UploadFile uploads base64-encoded content to grok.com/rest/app-chat/upload-file.
func UploadFile(ctx context.Context, client *Client, filename, mimeType, b64 string) (fileID, fileURI string, err error) {
	if client == nil {
		return "", "", errors.New("grok client is nil")
	}
	body, err := client.DoPostJSON(ctx, AssetsUploadEndpoint, BaseURL, BaseURL+"/", map[string]any{
		"fileName":     filename,
		"fileMimeType": mimeType,
		"content":      b64,
	})
	if err != nil {
		return "", "", err
	}
	var res struct {
		FileMetadataID string `json:"fileMetadataId"`
		FileID         string `json:"fileId"`
		FileURI        string `json:"fileUri"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", "", fmt.Errorf("parse grok upload response: %w", err)
	}
	id := strings.TrimSpace(res.FileMetadataID)
	if id == "" {
		id = strings.TrimSpace(res.FileID)
	}
	return id, strings.TrimSpace(res.FileURI), nil
}

// UploadBytes encodes raw bytes as base64 and uploads them to Grok.
func UploadBytes(ctx context.Context, client *Client, filename, mimeType string, data []byte) (string, string, error) {
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	if filename == "" {
		filename = "upload.bin"
	}
	return UploadFile(ctx, client, filename, mimeType, base64.StdEncoding.EncodeToString(data))
}

// UploadFromInput uploads either an HTTP(S) URL or a data URI to Grok.
func UploadFromInput(ctx context.Context, client *Client, input string) (string, string, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", "", errors.New("empty file input")
	}
	if strings.HasPrefix(trimmed, "data:") {
		fn, b64, ct, err := ParseDataURI(trimmed)
		if err != nil {
			return "", "", err
		}
		return UploadFile(ctx, client, fn, ct, b64)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", errors.New("file input must be an http(s) URL or data URI")
	}
	raw, ct, err := client.DoGetBytes(ctx, trimmed, u.Scheme+"://"+u.Host, u.Scheme+"://"+u.Host+"/")
	if err != nil {
		return "", "", fmt.Errorf("fetch input URL: %w", err)
	}
	if ct == "" {
		ct = InferContentType(trimmed)
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	fn := path.Base(u.Path)
	if fn == "" || fn == "." || fn == "/" {
		fn = "download"
	}
	return UploadBytes(ctx, client, fn, ct, raw)
}

// CreateMediaPost creates a Grok media post (used by image-edit and video generation).
func CreateMediaPost(ctx context.Context, client *Client, mediaType, mediaURL, prompt, referer string) (string, error) {
	payload := map[string]any{"mediaType": mediaType}
	if strings.TrimSpace(mediaURL) != "" {
		payload["mediaUrl"] = mediaURL
	}
	if strings.TrimSpace(prompt) != "" {
		payload["prompt"] = prompt
	}
	if referer == "" {
		referer = BaseURL + "/imagine"
	}
	body, err := client.DoPostJSON(ctx, MediaPostEndpoint, BaseURL, referer, payload)
	if err != nil {
		return "", err
	}
	var res struct {
		Post struct {
			ID string `json:"id"`
		} `json:"post"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("parse create-media-post response: %w", err)
	}
	postID := strings.TrimSpace(res.Post.ID)
	if postID == "" {
		return "", errors.New("grok create-media-post returned empty post id")
	}
	return postID, nil
}
