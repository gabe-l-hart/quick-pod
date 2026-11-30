package decision

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gabe-l-hart/podcasts/internal/prompts"
)

func testRegistry(t *testing.T) *prompts.Registry {
	t.Helper()
	r, err := prompts.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSystemoneDecide(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/systemone") {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"pass":{"type":"noul","noul":0.82,"confidence":0.9}},"usage":{"input_tokens":10,"output_tokens":0}}`)
	}))
	defer srv.Close()

	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	res, err := model.Decide(context.Background(), Input{Topic: "test topic", ScriptSummary: "hello", CritiqueSummary: "score 0.9"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass {
		t.Fatalf("expected pass, got %+v", res)
	}
	if res.Score != 0.82 {
		t.Fatalf("score = %v", res.Score)
	}
}

func TestSystemoneDecideSendsExpandedPrompt(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"pass":{"type":"noul","noul":0.9}}}`)
	}))
	defer srv.Close()

	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	res, err := model.Decide(context.Background(), Input{Topic: "test topic", ScriptSummary: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass {
		t.Fatalf("expected pass, got %+v", res)
	}
	questions, ok := got["questions"].(map[string]any)
	if !ok {
		t.Fatalf("missing questions object in request body: %v", got)
	}
	pass, ok := questions["pass"].(map[string]any)
	if !ok {
		t.Fatalf("missing pass question: %v", questions)
	}
	instructions, _ := pass["instructions"].(string)
	for _, must := range []string{"topic_fit", "accuracy", "coverage", "length", "engagement", "0.25", "0.30", "0.20", "0.15", "0.10", "0.5"} {
		if !strings.Contains(instructions, must) {
			t.Fatalf("instructions missing %q:\n%s", must, instructions)
		}
	}
	criteria, ok := pass["criteria"].(map[string]any)
	if !ok {
		t.Fatalf("missing criteria object: %v", pass)
	}
	for _, key := range []string{"true", "false"} {
		v, _ := criteria[key].(string)
		if !strings.Contains(v, "0.5") {
			t.Fatalf("criteria[%q] missing pass threshold text: %q", key, v)
		}
	}
}

func TestSystemoneFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"pass":{"type":"noul","noul":0.31}},"usage":{"input_tokens":10,"output_tokens":0}}`)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	res, err := model.Decide(context.Background(), Input{Topic: "test topic"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Pass {
		t.Fatalf("expected fail, got %+v", res)
	}
}

func TestSystemoneHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"bad request"}`)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	_, err := model.Decide(context.Background(), Input{Topic: "test"})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestSystemoneRequiresPrompts(t *testing.T) {
	model := NewSystemone("http://127.0.0.1:1", "model-name", "", "", 0.5, nil, nil, false)
	if _, err := model.Decide(context.Background(), Input{Topic: "test"}); err == nil {
		t.Fatal("expected error when prompts registry is nil")
	}
}
