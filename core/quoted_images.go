package core

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"image"
	"io"
	"os"
	"strings"

	"github.com/godwit-email/godwit/core/mail"
	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/imagefetch"
)

const quoteImageCountMax = 32
const quoteImageBytesMax = 2 << 20
const quoteImagesTotalMax = 10 << 20

// copyQuoteImages makes source image references draft-owned before saving the quote.
// The source is looked up again through the same account and access scope as buildDraft.
func (s *Service) copyQuoteImages(ctx context.Context, d Draft, sourceAccount int64) (Draft, error) {
	orig, err := s.sourceMessage(ctx, sourceAccount, d.SourceMessageID)
	if err != nil {
		return Draft{}, err
	}
	if len(orig.HTML) > 2<<20 {
		if strings.Contains(strings.ToLower(orig.HTML), "cid:") {
			return Draft{}, ErrTooLarge
		}
		return d, nil
	}
	candidates := map[string]bool{}
	for _, id := range mail.CIDs(orig.HTML) {
		if id != "" {
			candidates[id] = true
		}
		if len(candidates) > quoteImageCountMax {
			return Draft{}, ErrTooLarge
		}
	}
	if len(candidates) == 0 {
		return d, nil
	}
	// The compose projection excludes references in scripts and disallowed elements.
	projected := mail.SanitizeDraft(mail.WithoutHiddenQuoteImages(mail.InlineStyles(orig.HTML)), candidates)
	ids := mail.CIDs(projected)
	if len(ids) == 0 {
		return d, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id, content_id, size FROM attachments WHERE message_id = ? AND inline = 1 ORDER BY id`, d.SourceMessageID)
	if err != nil {
		return Draft{}, err
	}
	type source struct{ id, size int64 }
	sources := map[string]source{}
	for _, r := range rows.Values {
		id := strings.TrimSpace(strings.Trim(strings.TrimSpace(store.Str(r[1])), "<>"))
		if _, exists := sources[id]; exists && candidates[id] {
			return Draft{}, fmt.Errorf("ambiguous quoted image %q", id)
		}
		sources[id] = source{store.Int(r[0]), store.Int(r[2])}
	}
	fetcher := s.newAttachmentFetcher(ctx)
	defer fetcher.close()
	remap := map[string]string{}
	budget := imagefetch.NewBudget()
	total := 0
	for _, id := range ids {
		if _, done := remap[id]; done {
			continue
		}
		src, ok := sources[id]
		if !ok {
			return Draft{}, fmt.Errorf("quoted image %q not found", id)
		}
		if src.size > quoteImageBytesMax {
			return Draft{}, ErrTooLarge
		}
		path, info, err := fetcher.get(src.id)
		if err != nil {
			return Draft{}, fmt.Errorf("quoted image %q: %w", id, err)
		}
		f, err := os.Open(path)
		if err != nil {
			return Draft{}, err
		}
		data, err := io.ReadAll(io.LimitReader(f, quoteImageBytesMax+1))
		cerr := f.Close()
		if err != nil {
			return Draft{}, err
		}
		if cerr != nil {
			return Draft{}, cerr
		}
		total += len(data)
		if len(data) > quoteImageBytesMax || total > quoteImagesTotalMax {
			return Draft{}, ErrTooLarge
		}
		format, pixels, err := imagefetch.Config(data)
		if err == nil && format == "gif" {
			pixels, err = imagefetch.GIFPixels(data)
		}
		if err != nil {
			return Draft{}, fmt.Errorf("quoted image %q: %w", id, err)
		}
		if err := budget.TakeInline(int64(len(data)), pixels); err != nil {
			return Draft{}, fmt.Errorf("quoted image %q: %w", id, err)
		}
		if format != "gif" {
			if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
				return Draft{}, fmt.Errorf("quoted image %q: %w", id, err)
			}
		}
		ct, clean, cid, err := inlineImage(data)
		if err != nil {
			return Draft{}, fmt.Errorf("quoted image %q: %w", id, err)
		}
		if _, _, err = s.addAttachment(ctx, d.ID, -1, info.Filename, ct, cid, clean); err != nil {
			return Draft{}, err
		}
		remap[id] = cid
	}
	orig.HTML = mail.ReplaceImages(projected, func(src string) string {
		if len(src) >= 4 && strings.EqualFold(src[:4], "cid:") {
			id := strings.TrimSpace(strings.Trim(strings.TrimSpace(src[4:]), "<>"))
			if cid := remap[id]; cid != "" {
				return "cid:" + cid
			}
		}
		return ""
	})
	keep := map[string]bool{}
	for _, cid := range remap {
		keep[cid] = true
	}
	st, err := s.loadSettings(ctx)
	if err != nil {
		return Draft{}, err
	}
	lang := cmp.Or(st.ReadingLanguage, st.UILanguage, s.opts.SystemLanguage)
	quote := `<blockquote data-godwit="quote" style="margin:0;padding:0;border:0">` + defuseRefs(mail.QuoteHTMLInWithCIDs(orig, lang, keep)) + `</blockquote>`
	d, err = s.GetDraft(ctx, d.ID)
	if err != nil {
		return Draft{}, err
	}
	ed, _, sig := mail.SplitDraft(d.HTML)
	d.HTML = mail.JoinDraft(ed, quote, sig)
	return s.saveDraft(ctx, d)
}
