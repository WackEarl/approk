package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/store"
)

func testPNGData(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func (en *env) imageClient(id string, share bool) *store.Client {
	en.t.Helper()
	c := &store.Client{ID: id, Name: "bot-" + id, TokenPrefix: "p" + id, TokenHash: "h" + id,
		Permissions: store.Permissions{AskDecision: true, ShareDocument: share}}
	if err := en.st.CreateClient(context.Background(), c); err != nil {
		en.t.Fatal(err)
	}
	return c
}

func TestDecisionAttachmentsNeedShareDocument(t *testing.T) {
	en := newEnv(t, nil)
	data := testPNGData(t)
	with := func(in *DecisionRequest) {
		in.Context = "![Login screen](a.png)"
		in.Attachments = []docs.Attachment{{Name: "a.png", Data: data}}
	}
	plain := en.imageClient("c1", false)
	// Text and context alone stay possible with ask_decision.
	if _, err := en.ask(plain, func(in *DecisionRequest) { in.Context = "## Why" }); err != nil {
		t.Fatalf("context without images: %v", err)
	}
	_, err := en.ask(plain, with)
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "attachments need the right share_document") {
		t.Fatalf("images without share_document: %v", err)
	}
	before := len(en.decisionAudit("decision_asked"))

	sharer := en.imageClient("c2", true)
	d, err := en.ask(sharer, with)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := en.st.DocumentByID(context.Background(), d.DocumentID)
	if err != nil || len(doc.Files) != 1 || doc.Files[0].Sha256 == "" {
		t.Fatalf("%+v %v", doc, err)
	}
	if n := len(en.decisionAudit("document_shared")); n != 1 {
		t.Errorf("%d document_shared entries, want 1 (for the document with images)", n)
	}
	if n := len(en.decisionAudit("decision_asked")); n != before+1 {
		t.Errorf("decision_asked entries %d, want %d", n, before+1)
	}
}

func TestDecisionAttachmentsValidation(t *testing.T) {
	en := newEnv(t, nil)
	c := en.imageClient("c1", true)
	data := testPNGData(t)
	other, err := en.ask(c, func(in *DecisionRequest) { in.Context = "x" })
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*DecisionRequest){
		"with document_id": func(in *DecisionRequest) {
			in.DocumentID = other.DocumentID
			in.Attachments = []docs.Attachment{{Name: "a.png", Data: data}}
		},
		"context and document_id": func(in *DecisionRequest) {
			in.Context, in.DocumentID = "![x](a.png)", other.DocumentID
			in.Attachments = []docs.Attachment{{Name: "a.png", Data: data}}
		},
		"without context": func(in *DecisionRequest) { in.Attachments = []docs.Attachment{{Name: "a.png", Data: data}} },
		"no alt text": func(in *DecisionRequest) {
			in.Context = "![](a.png)"
			in.Attachments = []docs.Attachment{{Name: "a.png", Data: data}}
		},
		"not an image": func(in *DecisionRequest) {
			in.Context = "![x](a.png)"
			in.Attachments = []docs.Attachment{{Name: "a.png", Mime: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("hi"))}}
		},
		"path without import_dir": func(in *DecisionRequest) {
			in.Context = "![x](a.png)"
			in.Attachments = []docs.Attachment{{Path: "a.png"}}
		},
	}
	for name, tweak := range cases {
		docsBefore, _ := en.st.Decisions(context.Background(), "", "", 100)
		if _, err := en.ask(c, tweak); !isValidation(err) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
		if after, _ := en.st.Decisions(context.Background(), "", "", 100); len(after) != len(docsBefore) {
			t.Errorf("%s: a decision was made", name)
		}
	}
}
