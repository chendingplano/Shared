package imagedescription

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/chendingplano/shared/go/api/llm"
)

type fakeClient struct {
	request llm.Request
	content string
	err     error
	calls   int
}

func (f *fakeClient) Complete(_ context.Context, r llm.Request) (*llm.Response, error) {
	f.calls++
	f.request = r
	return &llm.Response{Content: f.content}, f.err
}
func (*fakeClient) Stream(context.Context, llm.Request, llm.StreamHandler) error {
	panic("unexpected stream")
}
func TestDescribe(t *testing.T) {
	data := []byte("\x89PNG\r\n\x1a\nimage")
	f := &fakeClient{content: " A diagram. "}
	got, err := Describe(context.Background(), f, llm.Request{Model: "test-vision", UserID: "user", RecordID: 42, RunID: 73}, data, "describe")
	if err != nil || got != "A diagram." {
		t.Fatalf("%q %v", got, err)
	}
	r := f.request
	if r.UserID != "user" || r.RecordID != 42 || r.RunID != 73 || r.Messages[0].Parts[1].MIME != "image/png" || r.Messages[0].Parts[1].ImageB64 != base64.StdEncoding.EncodeToString(data) {
		t.Fatalf("bad request: %+v", r)
	}
	for _, bad := range [][]byte{nil, []byte("not an image"), make([]byte, MaxBytes+1)} {
		before := f.calls
		if _, err := Describe(context.Background(), f, r, bad, "describe"); err == nil || f.calls != before {
			t.Fatal("invalid image reached provider")
		}
	}
	f.content = " "
	if _, err := Describe(context.Background(), f, r, data, "describe"); err == nil {
		t.Fatal("empty description accepted")
	}
	want := errors.New("provider failed")
	f.err = want
	if _, err := Describe(context.Background(), f, r, data, "describe"); !errors.Is(err, want) {
		t.Fatalf("lost provider failure: %v", err)
	}
}
