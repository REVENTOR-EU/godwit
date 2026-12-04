package core

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestQuotedImagesMissingRollsBack(t *testing.T) {
	e := newSendEnv(t, false)
	raw := "From: a@example.org\r\nTo: alice@example.com\r\nMessage-ID: <missing-quote@example.org>\r\nSubject: X\r\nContent-Type: text/html\r\n\r\n<img src=\"cid:missing\">"
	e.put(t, "INBOX", raw)
	e.sync(t)
	_, err := e.s.NewDraft(bg, e.acc.ID, "reply", e.idOf(t, "missing-quote@example.org"))
	require.ErrorContains(t, err, "quoted image")
	assert.Zero(t, e.count(t, "SELECT count(*) FROM drafts"))
	assert.Zero(t, e.count(t, "SELECT count(*) FROM draft_attachments"))
}

func TestQuotedImagesIgnoreHiddenReferences(t *testing.T) {
	e := newSendEnv(t, false)
	raw := "From: a@example.org\r\nTo: alice@example.com\r\nMessage-ID: <hidden-quote@example.org>\r\nSubject: X\r\nContent-Type: text/html\r\n\r\n<div style=\"display:none\"><img src=\"cid:missing\"></div><p>visible</p>"
	e.put(t, "INBOX", raw)
	e.sync(t)
	d, err := e.s.NewDraft(bg, e.acc.ID, "reply", e.idOf(t, "hidden-quote@example.org"))
	require.NoError(t, err)
	assert.Empty(t, d.Attachments)
	assert.Contains(t, d.HTML, "visible")
}
