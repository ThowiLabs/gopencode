package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ThowiLabs/gopencode/internal/image"
)

// Vision: attaching an image to the prompt, ported from opencode.
//
// Opencode's gestures (packages/tui/src/component/prompt/index.tsx
// prompt.paste + pasteAttachment, packages/tui/src/prompt/
// attachment.ts, packages/core/src/session/prompt.ts):
//   - "@<file>" in the composer picks a file; an image becomes an
//     attachment shown as an "[Image N]" chip in the prompt text,
//     and is sent with the turn as an image_url part.
//   - ctrl+v pastes a clipboard image as a data: attachment.
//
// Gopencode ports the "@" gesture only. Paste is not portable
// here: a Bubble Tea TUI in a raw terminal has no way to read a
// clipboard image (OSC52 carries text only), while opencode's TUI
// reads it through its own clipboard context. The "@" popup
// already exists (mention.go, cloned 1:1 from ocd), so picking an
// image file from it is the attach gesture — no new key or menu.
//
// The image is read and normalized when picked (not at submit):
// a failure is reported in the transcript right away, and a
// successful attach is visible as the "@<path>" token in the
// composer. Submit rewrites each surviving token to "[Image N]"
// (opencode's chip label) and sends the images with the turn; an
// image whose token was deleted before submit is dropped, like
// opencode drops a file whose mention text is gone.

// pendingImage is one image attached to the composer text: the
// normalized image plus the "@<path>" token that stands for it
// in the text.
type pendingImage struct {
	img   image.AttachedImage
	token string // "@" + the relative path as inserted, e.g. "@shot.png"
}

// imageExtensions are the file types the "@" popup treats as
// attachable images (opencode attaches any file, but only
// image/* mimes become image parts; LoadFile re-checks the
// bytes, so an extension match never smuggles a non-image in).
func isImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".heic", ".heif", ".avif":
		return true
	}
	return false
}

// attachImageFile attaches the image at rel (a path relative to
// the working directory, as the "@" popup inserts it). It is a
// no-op for non-images and for paths that no longer exist (the
// popup only ever lists files that do). A file that exists but
// cannot be normalized (too big, corrupt) is reported in the
// transcript and not attached. Attaching the same path twice
// keeps the first copy.
func (m *Model) attachImageFile(rel string) {
	if !isImagePath(rel) {
		return
	}
	full := filepath.Join(m.cwd, rel)
	if _, err := os.Stat(full); err != nil {
		return
	}
	for _, p := range m.pendingImages {
		if p.img.Path == full {
			return
		}
	}
	img, err := image.LoadFile(full)
	if err != nil {
		m.append(Message{Role: "system", Body: fmt.Sprintf("Could not attach image %s: %v", rel, err)})
		return
	}
	m.pendingImages = append(m.pendingImages, pendingImage{img: img, token: "@" + rel})
}

// takePendingImages takes the composer's attachments into the
// message being sent: each image whose "@<path>" token is still
// in text has the token rewritten to "[Image N]" (opencode's
// chip label) and joins the returned images, in attach order.
// Images whose token is gone are dropped. The pending list is
// cleared either way: a sent turn owns its images now.
func (m *Model) takePendingImages(text string) (string, []image.AttachedImage) {
	if len(m.pendingImages) == 0 {
		return text, nil
	}
	var imgs []image.AttachedImage
	for _, p := range m.pendingImages {
		at, ok := findToken(text, p.token)
		if !ok {
			continue
		}
		n := len(imgs) + 1
		chip := fmt.Sprintf("[Image %d]", n)
		text = text[:at] + chip + text[at+len(p.token):]
		imgs = append(imgs, p.img)
	}
	m.pendingImages = nil
	return text, imgs
}

// findToken finds token in text at a word boundary: the token
// must end at the text's end or before whitespace, so "@shot.png"
// does not match inside "@shot.png.bak".
func findToken(text, token string) (int, bool) {
	for from := 0; from < len(text); {
		at := strings.Index(text[from:], token)
		if at < 0 {
			return 0, false
		}
		at += from
		after := at + len(token)
		if after == len(text) || text[after] == ' ' || text[after] == '\t' || text[after] == '\n' || text[after] == '\r' {
			return at, true
		}
		from = after
	}
	return 0, false
}
