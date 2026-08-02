package document_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zulkhair/pustaka/backend/internal/adapter/blob"
	"github.com/zulkhair/pustaka/backend/internal/app/document"
	"github.com/zulkhair/pustaka/backend/internal/domain"
	"github.com/zulkhair/pustaka/backend/internal/testsupport"
)

type fakeRunner struct {
	text  string
	calls int
}

func (f *fakeRunner) Run(_ context.Context, page domain.Page, _ []byte) (domain.OCRResult, error) {
	f.calls++
	return domain.OCRResult{PageID: page.ID, Model: "fake", Text: f.text, Status: domain.StatusDone}, nil
}

// errRunner stands in for an unreachable OCR backend (e.g. Ollama down).
type errRunner struct{ calls int }

func (f *errRunner) Run(_ context.Context, _ domain.Page, _ []byte) (domain.OCRResult, error) {
	f.calls++
	return domain.OCRResult{}, errors.New("ocr backend unavailable")
}

func TestAddPagePhotoMode(t *testing.T) {
	st, cleanup := testsupport.NewTestStore(t)
	defer cleanup()
	bs := blob.NewMemory()
	svc := document.New(st, bs)
	ctx := context.Background()
	uid := newUser(t, st)

	doc, err := svc.Create(ctx, uid, "Photos", domain.ModePhoto)
	require.NoError(t, err)

	runner := &fakeRunner{text: "# page one"}
	res, err := svc.AddPage(ctx, uid, doc.ID, []byte("img-bytes"), runner)
	require.NoError(t, err)
	require.Equal(t, 1, res.Page.PageNumber)
	require.NotNil(t, res.Page.ImagePath)
	require.NotNil(t, res.Page.ThumbPath)
	require.Equal(t, "# page one", res.OCRText)
	require.Equal(t, 1, runner.calls)

	// image is retrievable from blob in photo mode
	got, err := bs.Get(*res.Page.ImagePath)
	require.NoError(t, err)
	require.Equal(t, []byte("img-bytes"), got)

	// page_count incremented
	d, err := st.GetDocument(ctx, doc.ID)
	require.NoError(t, err)
	require.Equal(t, 1, d.PageCount)
}

func TestAddPageTextModeDiscardsImage(t *testing.T) {
	st, cleanup := testsupport.NewTestStore(t)
	defer cleanup()
	bs := blob.NewMemory()
	svc := document.New(st, bs)
	ctx := context.Background()
	uid := newUser(t, st)

	doc, err := svc.Create(ctx, uid, "Text", domain.ModeText)
	require.NoError(t, err)

	res, err := svc.AddPage(ctx, uid, doc.ID, []byte("img"), &fakeRunner{text: "transcribed"})
	require.NoError(t, err)
	require.Nil(t, res.Page.ImagePath, "text mode must not persist the image")
	require.Equal(t, "transcribed", res.OCRText)
}

// A failed OCR must not wedge the document: the page row it left behind is
// still counted, so the next upload gets a fresh page number instead of
// colliding on (document_id, page_number).
func TestAddPageAfterOCRFailure(t *testing.T) {
	st, cleanup := testsupport.NewTestStore(t)
	defer cleanup()
	svc := document.New(st, blob.NewMemory())
	ctx := context.Background()
	uid := newUser(t, st)

	doc, err := svc.Create(ctx, uid, "Photos", domain.ModePhoto)
	require.NoError(t, err)

	_, err = svc.AddPage(ctx, uid, doc.ID, []byte("img-1"), &errRunner{})
	require.Error(t, err, "OCR failure must surface to the caller")

	// The failed page is retained so it can be re-OCR'd later.
	pages, err := st.ListPagesByDocument(ctx, doc.ID)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	require.Equal(t, domain.StatusFailed, pages[0].Status)

	// page_count must match the rows that actually exist.
	d, err := st.GetDocument(ctx, doc.ID)
	require.NoError(t, err)
	require.Equal(t, 1, d.PageCount, "failed page must still be counted")

	// The retry must succeed rather than hitting a duplicate page_number.
	res, err := svc.AddPage(ctx, uid, doc.ID, []byte("img-2"), &fakeRunner{text: "ok"})
	require.NoError(t, err)
	require.Equal(t, 2, res.Page.PageNumber)
}

// Page numbering is derived from the pages themselves, so a page_count that
// has drifted (older rows predate the counter fix) cannot cause a collision.
func TestAddPageSurvivesStalePageCount(t *testing.T) {
	st, cleanup := testsupport.NewTestStore(t)
	defer cleanup()
	svc := document.New(st, blob.NewMemory())
	ctx := context.Background()
	uid := newUser(t, st)

	doc, err := svc.Create(ctx, uid, "Photos", domain.ModePhoto)
	require.NoError(t, err)

	// Page 1 exists but the document's counter still reads 0 — the exact
	// state left by the pre-fix OCR-failure path.
	_, err = st.CreatePage(ctx, domain.CreatePageParams{
		ID: "stale-page-1", DocumentID: doc.ID, PageNumber: 1, Status: domain.StatusFailed,
	})
	require.NoError(t, err)

	res, err := svc.AddPage(ctx, uid, doc.ID, []byte("img"), &fakeRunner{text: "ok"})
	require.NoError(t, err)
	require.Equal(t, 2, res.Page.PageNumber)
}

func TestAddPageOwnerScoped(t *testing.T) {
	st, cleanup := testsupport.NewTestStore(t)
	defer cleanup()
	svc := document.New(st, blob.NewMemory())
	ctx := context.Background()
	owner := newUser(t, st)
	other := newUser(t, st)
	doc, err := svc.Create(ctx, owner, "D", domain.ModePhoto)
	require.NoError(t, err)

	_, err = svc.AddPage(ctx, other, doc.ID, []byte("img"), &fakeRunner{text: "x"})
	require.ErrorIs(t, err, domain.ErrNotFound)
}
