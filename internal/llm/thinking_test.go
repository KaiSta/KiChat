package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestThinkingLevelsFromModelListings(t *testing.T) {
	serve := func(t *testing.T, routes map[string]string) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, ok := routes[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("deepseek keeps advertised levels and adds off", func(t *testing.T) {
		srv := serve(t, map[string]string{
			"/models": `{"data":[{"id":"deepseek-flash","context_window":4096,"effort":{"supported_levels":["low","high","xhigh","max"],"default_level":"high"}}]}`,
		})
		models, err := newDeepSeekProvider("deepseek", "DeepSeek", srv.URL, "k").ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"off", "low", "high", "xhigh", "max"}
		if !reflect.DeepEqual(models[0].ThinkingLevels, want) {
			t.Errorf("levels = %v, want %v", models[0].ThinkingLevels, want)
		}
	})

	t.Run("groq offers the levels its API accepts", func(t *testing.T) {
		srv := serve(t, map[string]string{
			"/openai/v1/models": `{"data":[{"id":"gpt-oss-20b","active":true,"context_window":4096,"input_modalities":["text"],"output_modalities":["text"],"supported_features":["reasoning"]},{"id":"plain","active":true,"context_window":4096,"input_modalities":["text"],"output_modalities":["text"],"supported_features":[]}]}`,
		})
		models, err := newGroqProvider("groq", "Groq", srv.URL, "k").ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		byID := map[string]ModelInfo{}
		for _, m := range models {
			byID[m.ID] = m
		}
		want := []string{"low", "medium", "high"}
		if !reflect.DeepEqual(byID["gpt-oss-20b"].ThinkingLevels, want) {
			t.Errorf("gpt-oss levels = %v, want %v", byID["gpt-oss-20b"].ThinkingLevels, want)
		}
		if len(byID["plain"].ThinkingLevels) != 0 {
			t.Errorf("plain levels = %v, want none", byID["plain"].ThinkingLevels)
		}
	})

	t.Run("mistral offers off and high", func(t *testing.T) {
		srv := serve(t, map[string]string{
			"/v1/models": `{"data":[{"id":"small","name":"small","max_context_length":4096,"capabilities":{"completion_chat":true,"reasoning":true}},{"id":"plain","name":"plain","max_context_length":4096,"capabilities":{"completion_chat":true}}]}`,
		})
		models, err := newMistralProvider("mistral", "Mistral", srv.URL, "k").ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		byID := map[string]ModelInfo{}
		for _, m := range models {
			byID[m.ID] = m
		}
		want := []string{"off", "high"}
		if !reflect.DeepEqual(byID["small"].ThinkingLevels, want) {
			t.Errorf("small levels = %v, want %v", byID["small"].ThinkingLevels, want)
		}
		if len(byID["plain"].ThinkingLevels) != 0 {
			t.Errorf("plain levels = %v, want none", byID["plain"].ThinkingLevels)
		}
	})

	t.Run("llama.cpp reads reasoning_effort_options including xhigh", func(t *testing.T) {
		props := `{"default_generation_settings":{"n_ctx":8192},"total_slots":1,
			"model_path":"/models/Qwen3-4B-Q4_K_M.gguf",
			"chat_template":"{%- if enable_thinking is defined %}{% endif %}",
			"chat_template_caps":{"supports_tool_calls":true,"reasoning_effort_options":["off","low","medium","xhigh","on"]}}`
		srv, _ := llamaCppServer(t, llamaCppListing, props, http.StatusOK)
		models, err := newLlamaCppProvider("llamacpp", "llama.cpp", srv.URL, "").ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"off", "low", "medium", "xhigh", "on"}
		if !reflect.DeepEqual(models[0].ThinkingLevels, want) {
			t.Errorf("levels = %v, want %v", models[0].ThinkingLevels, want)
		}
	})

	t.Run("lm studio reads allowed_options from v1 listing", func(t *testing.T) {
		srv := serve(t, map[string]string{
			"/api/v0/models": `{"data":[{"id":"qwen/qwen3.8-27b","object":"model","type":"llm","state":"not-loaded","max_context_length":8192}]}`,
			"/api/v1/models": `{"models":[{"key":"qwen/qwen3.8-27b","capabilities":{"reasoning":{"allowed_options":["off","low","medium","xhigh","on"],"default":"xhigh"}}}]}`,
		})
		models, err := newLMStudioProvider(srv.URL, "").ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"off", "low", "medium", "xhigh", "on"}
		if !reflect.DeepEqual(models[0].ThinkingLevels, want) {
			t.Errorf("levels = %v, want %v", models[0].ThinkingLevels, want)
		}
	})

	t.Run("ollama reads thinking values from show", func(t *testing.T) {
		srv := serve(t, map[string]string{
			"/api/tags": `{"models":[{"name":"qwen3.8:27b"}]}`,
			"/api/ps":   `{"models":[]}`,
			"/api/show": `{"details":{"family":"qwen3","parameter_size":"27B","quantization_level":"Q4"},"capabilities":["completion","tools","thinking"],"thinking":{"values":[false,"low","medium","xhigh"],"default":"medium"}}`,
		})
		models, err := newOllamaProvider(srv.URL).ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"off", "low", "medium", "xhigh"}
		if !reflect.DeepEqual(models[0].ThinkingLevels, want) {
			t.Errorf("levels = %v, want %v", models[0].ThinkingLevels, want)
		}
	})
}

func TestAdvertisedThinkingLevel(t *testing.T) {
	offered := []string{"off", "low", "xhigh"}
	if got := AdvertisedThinkingLevel("XHIGH", offered); got != "xhigh" {
		t.Errorf("XHIGH = %q, want xhigh", got)
	}
	if got := AdvertisedThinkingLevel("none", offered); got != "off" {
		t.Errorf("none = %q, want off", got)
	}
	if got := AdvertisedThinkingLevel("high", offered); got != "" {
		t.Errorf("high = %q, want empty for an unadvertised level", got)
	}
	if got := AdvertisedThinkingLevel("xhigh", nil); got != "" {
		t.Errorf("xhigh with no offered levels = %q, want empty", got)
	}
}

func TestProvidersSendSelectedReasoningLevel(t *testing.T) {
	// captureCompat starts a server that records the chat body and answers SSE.
	captureCompat := func(t *testing.T, provider func(string) *openAICompatProvider, req ChatRequest) map[string]any {
		t.Helper()
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			} else {
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		events, err := provider(srv.URL).Chat(context.Background(), req)
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		for range events {
		}
		return body
	}
	request := func(level string) ChatRequest {
		return ChatRequest{
			Model:           "m",
			Messages:        []Message{{Role: RoleUser, Content: "hi"}},
			ReasoningEffort: level,
		}
	}

	t.Run("groq sends a named level", func(t *testing.T) {
		body := captureCompat(t, func(url string) *openAICompatProvider {
			return newGroqProvider("groq", "Groq", url, "k")
		}, request("high"))
		if body["reasoning_effort"] != "high" {
			t.Errorf("reasoning_effort = %v, want high", body["reasoning_effort"])
		}
	})

	t.Run("deepseek sends xhigh", func(t *testing.T) {
		body := captureCompat(t, func(url string) *openAICompatProvider {
			return newDeepSeekProvider("deepseek", "DeepSeek", url, "k")
		}, request("xhigh"))
		if body["reasoning_effort"] != "xhigh" {
			t.Errorf("reasoning_effort = %v, want xhigh", body["reasoning_effort"])
		}
	})

	t.Run("mistral maps off to none and sends high", func(t *testing.T) {
		body := captureCompat(t, func(url string) *openAICompatProvider {
			return newMistralProvider("mistral", "Mistral", url, "k")
		}, request("off"))
		if body["reasoning_effort"] != "none" {
			t.Errorf("off reasoning_effort = %v, want none", body["reasoning_effort"])
		}
		body = captureCompat(t, func(url string) *openAICompatProvider {
			return newMistralProvider("mistral", "Mistral", url, "k")
		}, request("high"))
		if body["reasoning_effort"] != "high" {
			t.Errorf("high reasoning_effort = %v, want high", body["reasoning_effort"])
		}
	})

	t.Run("lm studio maps off to none, on to a graded effort, and keeps xhigh", func(t *testing.T) {
		for _, tc := range []struct{ level, want string }{{"off", "none"}, {"on", "medium"}, {"xhigh", "xhigh"}} {
			body := captureCompat(t, func(url string) *openAICompatProvider {
				return newLMStudioProvider(url, "")
			}, request(tc.level))
			if body["reasoning_effort"] != tc.want {
				t.Errorf("level %q: reasoning_effort = %v, want %s", tc.level, body["reasoning_effort"], tc.want)
			}
			if v, ok := body["enable_thinking"]; ok {
				t.Errorf("level %q: unexpected enable_thinking = %v", tc.level, v)
			}
		}
	})

	t.Run("llama.cpp sends the level through template kwargs", func(t *testing.T) {
		props := `{"default_generation_settings":{"n_ctx":8192},"model_path":"/models/Qwen3-4B-Q4_K_M.gguf",
			"chat_template":"{%- if enable_thinking is defined %}{% endif %}",
			"chat_template_caps":{"supports_tool_calls":true,"reasoning_effort_options":["none","low","medium","xhigh"]}}`
		send := func(level string) map[string]any {
			t.Helper()
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/props":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, props)
				default:
					_ = json.NewDecoder(r.Body).Decode(&body)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
					fmt.Fprint(w, "data: [DONE]\n\n")
				}
			}))
			defer srv.Close()
			events, err := newLlamaCppProvider("llamacpp", "llama.cpp", srv.URL, "").Chat(context.Background(), request(level))
			if err != nil {
				t.Fatalf("Chat %s: %v", level, err)
			}
			for range events {
			}
			return body
		}
		kwargs, _ := send("xhigh")["chat_template_kwargs"].(map[string]any)
		if kwargs["reasoning_effort"] != "xhigh" {
			t.Errorf("chat_template_kwargs = %v, want reasoning_effort xhigh", kwargs)
		}
		if got, ok := kwargs["enable_thinking"].(bool); !ok || !got {
			t.Errorf("chat_template_kwargs enable_thinking = %v, want true", kwargs["enable_thinking"])
		}
		kwargs, _ = send("off")["chat_template_kwargs"].(map[string]any)
		if kwargs["reasoning_effort"] != "none" || kwargs["enable_thinking"] != false {
			t.Errorf("off chat_template_kwargs = %v, want reasoning_effort none and enable_thinking false", kwargs)
		}
	})

	t.Run("llama.cpp turns off by enable_thinking when no off level is advertised", func(t *testing.T) {
		// Qwen4 advertises only named levels and rejects reasoning_effort none.
		props := `{"chat_template":"{%- if enable_thinking is defined %}{% endif %}",
			"chat_template_caps":{"reasoning_effort_levels":["low","high","xhigh"]}}`
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/props":
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, props)
			default:
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			}
		}))
		defer srv.Close()
		events, err := newLlamaCppProvider("llamacpp", "llama.cpp", srv.URL, "").Chat(context.Background(), request("off"))
		if err != nil {
			t.Fatalf("Chat off: %v", err)
		}
		for range events {
		}
		kwargs, _ := body["chat_template_kwargs"].(map[string]any)
		if _, sent := kwargs["reasoning_effort"]; sent {
			t.Errorf("chat_template_kwargs = %v, want no reasoning_effort when the template advertises no off level", kwargs)
		}
		if got, ok := kwargs["enable_thinking"].(bool); !ok || got {
			t.Errorf("chat_template_kwargs enable_thinking = %v, want false", kwargs["enable_thinking"])
		}
	})

	t.Run("ollama sends the level string and off as false", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "application/x-ndjson")
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`+"\n")
		}))
		defer srv.Close()
		events, err := newOllamaProvider(srv.URL).Chat(context.Background(), request("xhigh"))
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		for range events {
		}
		if body["think"] != "xhigh" {
			t.Errorf("think = %v, want xhigh", body["think"])
		}
		events, err = newOllamaProvider(srv.URL).Chat(context.Background(), request("off"))
		if err != nil {
			t.Fatalf("Chat off: %v", err)
		}
		for range events {
		}
		if got, ok := body["think"].(bool); !ok || got {
			t.Errorf("think = %v, want false", body["think"])
		}
	})
}
