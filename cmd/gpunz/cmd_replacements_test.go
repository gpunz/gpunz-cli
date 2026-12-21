package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestReplacementDisplays(t *testing.T) {
	cases := []struct {
		name, lang string
		fields     map[string]any
		want       []string
		absent     []string
	}{
		{"chain EN", "en", map[string]any{"replaced_by": "i_b", "replaced_by_final": "i_c"}, []string{"Replaced", "i_a", "Current ID: i_c", "gpunz show i_c"}, nil},
		{"chain RU", "ru", map[string]any{"replaced_by": "i_b", "replaced_by_final": "i_c"}, []string{"Заменён", "i_a", "Актуальный ID: i_c", "gpunz show i_c"}, nil},
		{"one hop", "en", map[string]any{"replaced_by": "i_b", "replaced_by_final": "i_b"}, []string{"Current ID: i_b"}, nil},
		{"older API", "en", map[string]any{"replaced_by": "i_b"}, []string{"Replaced", "Next ID: i_b", "gpunz show i_b"}, []string{"Current ID:"}},
		{"unresolved chain", "en", map[string]any{"replaced_by": "i_b", "replaced_by_final": nil}, []string{"Replaced", "Next ID: i_b"}, []string{"Current ID:"}},
		{"ordinary instance", "en", nil, []string{"i_a"}, []string{"Replaced", "Current ID:", "Next ID:"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := map[string]any{"id": "i_a", "status": "failed", "gpu": map[string]any{"name": "RTX 4090", "count": 1}}
			for k, v := range tc.fields {
				in[k] = v
			}
			requests := []string{}
			srv := fakeAPI(t, map[string]http.HandlerFunc{
				"GET /api/v1/instances/{id}": func(w http.ResponseWriter, r *http.Request) {
					requests = append(requests, r.URL.Path)
					writeJSON(w, 200, in)
				},
				"GET /api/v1/instances": func(w http.ResponseWriter, r *http.Request) {
					requests = append(requests, r.URL.Path)
					writeJSON(w, 200, map[string]any{"data": []any{in}, "next_cursor": nil})
				},
			})
			for _, args := range [][]string{{"show", "i_a"}, {"ls", "--all"}} {
				h := newHarness(t, map[string]string{"GPUNZ_API_URL": srv.URL, "GPUNZ_API_KEY": "gpz_test", "LANG": tc.lang}, "")
				if code := h.run(args...); code != 0 {
					t.Fatalf("exit %d: %s", code, h.errb)
				}
				for _, want := range tc.want {
					if !strings.Contains(h.out.String(), want) {
						t.Errorf("%v missing %q: %s", args, want, h.out)
					}
				}
				for _, absent := range tc.absent {
					if strings.Contains(h.out.String(), absent) {
						t.Errorf("%v contains %q: %s", args, absent, h.out)
					}
				}
			}
			if !reflect.DeepEqual(requests, []string{"/api/v1/instances/i_a", "/api/v1/instances"}) {
				t.Errorf("unexpected requests: %v", requests)
			}
		})
	}
}

func TestReplacementJSONStaysRaw(t *testing.T) {
	in := map[string]any{"id": "i_a", "replaced_by": "i_b", "replaced_by_final": "i_c"}
	srv := fakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/instances/{id}": func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, in) },
		"GET /api/v1/instances":      func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]any{"data": []any{in}}) },
	})
	for _, args := range [][]string{{"--json", "show", "i_a"}, {"--json", "ls", "--all"}} {
		h := newHarness(t, map[string]string{"GPUNZ_API_URL": srv.URL, "GPUNZ_API_KEY": "gpz_test"}, "")
		if code := h.run(args...); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if !json.Valid(h.out.Bytes()) || strings.Contains(h.out.String(), "Current ID:") || !strings.Contains(h.out.String(), `"replaced_by_final": "i_c"`) {
			t.Fatalf("unexpected JSON: %s", h.out)
		}
	}
}

func TestReplacementNeverRedirectsMutations(t *testing.T) {
	for _, args := range [][]string{{"destroy", "i_a", "-y"}, {"stop", "i_a"}, {"start", "i_a"}} {
		t.Run(args[0], func(t *testing.T) {
			requests := []string{}
			srv := fakeAPI(t, map[string]http.HandlerFunc{
				"/api/v1/": func(w http.ResponseWriter, r *http.Request) {
					requests = append(requests, r.Method+" "+r.URL.Path)
					writeJSON(w, 200, map[string]any{"id": "i_a", "status": "failed", "replaced_by": "i_b", "replaced_by_final": "i_c"})
				},
			})
			h := newHarness(t, map[string]string{"GPUNZ_API_URL": srv.URL, "GPUNZ_API_KEY": "gpz_test"}, "")
			if code := h.run(args...); code != 0 {
				t.Fatalf("exit %d: %s", code, h.errb)
			}
			want := "POST /api/v1/instances/i_a/" + args[0]
			if args[0] == "destroy" {
				want = "DELETE /api/v1/instances/i_a"
			}
			if !reflect.DeepEqual(requests, []string{want}) {
				t.Fatalf("mutation redirected or extra request: %v", requests)
			}
		})
	}
}
