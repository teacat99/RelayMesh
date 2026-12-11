package mcp

import (
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #366：MCP 回执里的图片直链。图片接口是匿名的，链接里的 ?hash= 就是取图凭据，所以链接必须带它；
// 而调用者的 MCP 令牌过去会被拼进链接（图片接口从来不看它），令牌因此进到模型上下文、会话记录和访问日志里，现在不能再出现。
func TestFormatSessionImagesBlock_LinkCarriesHashAndNeverTheToken(t *testing.T) {
	srv := setupTestMCPServer(t)
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
	const secret = "mcp-secret-token-zzz-do-not-leak"
	sess := &model.FeedbackSession{
		ID:     "sess-linkgate",
		Images: []model.SessionImage{{Name: "a.png", Format: "png", Data: png}},
	}
	cc := &CredentialContext{TokenString: secret, BaseURL: "https://hub.example.test"}

	out := srv.formatSessionImagesBlock(sess, cc, false)
	want := "https://hub.example.test/api/v1/sessions/sess-linkgate/images/0?hash=" + model.ImageContentHash(png)
	if !strings.Contains(out, want) {
		t.Fatalf("回执里的直链应带内容哈希 %s，实际：\n%s", want, out)
	}
	if strings.Contains(out, secret) || strings.Contains(out, "token=") {
		t.Fatalf("回执里不能出现调用者的令牌，实际：\n%s", out)
	}

	// 已经存了哈希的图片，链接用存的哈希（与图片接口核对时用的是同一个值）。
	sess.Images[0].Hash = "feedfacecafe0123"
	out = srv.formatSessionImagesBlock(sess, cc, false)
	if !strings.Contains(out, "/images/0?hash=feedfacecafe0123") {
		t.Fatalf("存了哈希时链接应使用存的哈希，实际：\n%s", out)
	}
}
