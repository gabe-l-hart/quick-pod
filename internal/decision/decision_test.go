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
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		t.Logf("request body: %s", raw)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"topic_fit":{"type":"score","score":0.9},"accuracy":{"type":"score","score":0.8},"coverage":{"type":"score","score":0.7},"length":{"type":"score","score":0.6},"engagement":{"type":"score","score":0.5}}}`)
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
	// weighted: (0.25*0.9 + 0.30*0.8 + 0.20*0.7 + 0.15*0.6 + 0.10*0.5) / 1.0
	want := 0.25*0.9 + 0.30*0.8 + 0.20*0.7 + 0.15*0.6 + 0.10*0.5
	if res.Score < want-0.001 || res.Score > want+0.001 {
		t.Fatalf("score = %v, want %v", res.Score, want)
	}
	if res.Scores["topic_fit"] != 0.9 {
		t.Fatalf("per-criterion score = %+v", res.Scores)
	}
}

func TestSystemoneDecideSendsMultiQuestionRequest(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"topic_fit":{"type":"score","score":1.0},"accuracy":{"type":"score","score":1.0},"coverage":{"type":"score","score":1.0},"length":{"type":"score","score":1.0},"engagement":{"type":"score","score":1.0}}}`)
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

	if _, ok := got["state"]; !ok {
		t.Fatalf("missing state in request body: %v", got)
	}
	questions, ok := got["questions"].(map[string]any)
	if !ok {
		t.Fatalf("missing questions object in request body: %v", got)
	}
	for _, name := range []string{"topic_fit", "accuracy", "coverage", "length", "engagement"} {
		q, ok := questions[name].(map[string]any)
		if !ok {
			t.Fatalf("missing question %q: %v", name, questions)
		}
		if q["type"] != "score" {
			t.Fatalf("question %q type = %v (want \"score\")", name, q["type"])
		}
		instructions, _ := q["instructions"].(string)
		if instructions == "" {
			t.Fatalf("question %q missing instructions", name)
		}
		criteria, ok := q["criteria"].([]any)
		if !ok || len(criteria) != 2 {
			t.Fatalf("question %q criteria = %v (want 2 levels)", name, q["criteria"])
		}
	}
	// state is sent once and shared by every question (cache hit)
	if len(questions) != 5 {
		t.Fatalf("expected 5 questions, got %d", len(questions))
	}
}

func TestSystemoneFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"topic_fit":{"type":"score","score":0.3},"accuracy":{"type":"score","score":0.2},"coverage":{"type":"score","score":0.1},"length":{"type":"score","score":0.4},"engagement":{"type":"score","score":0.3}}}`)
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

func TestSystemoneChecksFailDecision(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"topic_fit":{"type":"score","score":1.0},"accuracy":{"type":"score","score":1.0},"coverage":{"type":"score","score":1.0},"length":{"type":"score","score":1.0},"engagement":{"type":"score","score":1.0}}}`)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	model.Checks = append(model.Checks, MinWordsCheck(1000))
	res, err := model.Decide(context.Background(), Input{Topic: "test topic", WordCount: 400})
	if err != nil {
		t.Fatal(err)
	}
	if res.Pass {
		t.Fatalf("expected fail due to min-words check, got %+v", res)
	}
	if !strings.Contains(res.Reason, "min") {
		t.Fatalf("reason should describe the failed check: %q", res.Reason)
	}
}

func TestMinWordsCheck(t *testing.T) {
	check := MinWordsCheck(500)
	if ok, _ := check(Input{WordCount: 499}); ok {
		t.Fatal("expected check to fail below minimum")
	}
	if ok, _ := check(Input{WordCount: 500}); !ok {
		t.Fatal("expected check to pass at minimum")
	}
	if ok, _ := check(Input{WordCount: 1000}); !ok {
		t.Fatal("expected check to pass above minimum")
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

func TestSystemoneParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"topic_fit":{"type":"score","score":0.9}}}`)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	if _, err := model.Decide(context.Background(), Input{Topic: "test"}); err == nil {
		t.Fatal("expected error for incomplete answers")
	}
}

func TestSystemoneCheckPlanClean(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		questions, ok := req["questions"].(map[string]any)
		if !ok || len(questions) != 1 {
			t.Fatalf("expected 1 question, got %v", req["questions"])
		}
		q, ok := questions["plan_duplication"].(map[string]any)
		if !ok {
			t.Fatalf("missing plan_duplication question: %v", questions)
		}
		if q["type"] != "score" {
			t.Fatalf("question type = %v (want score)", q["type"])
		}
		state, _ := req["state"].(string)
		if !strings.Contains(state, "Plan:") {
			t.Fatalf("state missing plan: %.200s", state)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"plan_duplication":{"type":"score","score":0.9}}}`)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	duplicated, err := model.CheckPlan(context.Background(), PlanInput{Topic: "t", PlanSummary: "1. [intro] Intro — ~200 words"})
	if err != nil {
		t.Fatal(err)
	}
	if duplicated {
		t.Fatal("expected clean plan")
	}
}

func TestSystemoneCheckPlanDuplicated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"plan_duplication":{"type":"score","score":0.2}}}`)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	duplicated, err := model.CheckPlan(context.Background(), PlanInput{Topic: "t", PlanSummary: "1. [intro] Intro — ~200 words"})
	if err != nil {
		t.Fatal(err)
	}
	if !duplicated {
		t.Fatal("expected duplicated plan")
	}
}

func TestSystemoneCheckPlanErrors(t *testing.T) {
	// HTTP failure
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	model := NewSystemone(srv.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	if _, err := model.CheckPlan(context.Background(), PlanInput{Topic: "t"}); err == nil {
		t.Fatal("expected error on HTTP failure")
	}

	// missing answer
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{}}`)
	}))
	defer srv2.Close()
	model2 := NewSystemone(srv2.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	if _, err := model2.CheckPlan(context.Background(), PlanInput{Topic: "t"}); err == nil {
		t.Fatal("expected error on missing answer")
	}

	// wrong answer type
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"answers":{"plan_duplication":{"type":"choice","choice":"fails"}}}`)
	}))
	defer srv3.Close()
	model3 := NewSystemone(srv3.URL+"/v1", "model-name", "/v1/systemone", "", 0.5, testRegistry(t), nil, false)
	if _, err := model3.CheckPlan(context.Background(), PlanInput{Topic: "t"}); err == nil {
		t.Fatal("expected error on wrong answer type")
	}

	// nil registry
	if _, err := NewSystemone("http://127.0.0.1:1/v1", "m", "/v1/systemone", "", 0.5, nil, nil, false).CheckPlan(context.Background(), PlanInput{Topic: "t"}); err == nil {
		t.Fatal("expected error when registry is nil")
	}
}
