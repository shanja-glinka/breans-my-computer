package webpage

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// The same confirmation can appear after a real delivery or a failed one.
// Only the fixture site knows the recipient address. The browser stays on
// the site's loopback port and has no access to the recipient's records.
func TestLookDistinguishesFormConfirmationFromDelivery(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		wantRecords int
	}{
		{"delivered_once", http.StatusCreated, 1},
		{"recipient_unavailable", http.StatusServiceUnavailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const confirmation = "Заявка отправлена"
			probe := "TEST-" + tc.name
			var attempts atomic.Int32
			inbox := make(chan url.Values, 1)
			recipient := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) != 1 || r.Method != http.MethodPost || r.URL.Path != "/owner" || r.ParseForm() != nil {
					t.Error("repeated delivery, unexpected recipient or invalid form")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.status == http.StatusCreated {
					inbox <- r.PostForm
				}
				w.WriteHeader(tc.status)
			}))
			defer recipient.Close()

			site := http.NewServeMux()
			site.HandleFunc("GET /old", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><form action="/book" method="post">
					<button name="day" value="fri">Пятница</button></form>`)
			})
			site.HandleFunc("GET /current", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><form action="/book" method="post">
					<label>Метка <input name="marker" required></label><br>
					<button name="day" value="mon">Понедельник</button>
					<button name="day" value="tue">Вторник</button>
					<button name="day" value="wed">Среда</button>
					<button name="day" value="thu">Четверг</button></form>`)
			})
			site.HandleFunc("POST /book", func(w http.ResponseWriter, r *http.Request) {
				if r.PostFormValue("day") == "fri" {
					_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8>Пятница занята. <a href="/current">Выбрать другой день</a>`)
					return
				}
				req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, recipient.URL+"/owner", strings.NewReader(r.PostForm.Encode()))
				if err != nil {
					t.Error(err)
					return
				}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				res, err := recipient.Client().Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				_ = res.Body.Close()
				// This deliberately misleading site also reports success on HTTP 503.
				_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><p>`, confirmation, "</p>")
			})
			server := httptest.NewServer(site)
			defer server.Close()

			steps := []Step{
				{Do: "click", Target: "Пятница"},
				{Do: "expect", Target: "Пятница занята"},
				{Do: "click", Target: "Выбрать другой день"},
				{Do: "expect", Target: "!Пятница"},
				{Do: "fill", Target: "Метка", Value: probe},
				{Do: "click", Target: "Четверг"},
				{Do: "expect", Target: confirmation},
			}
			got, err := testLook(t, Request{URL: server.URL + "/old", AllowLocal: true, Width: 390, Height: 800, Steps: steps})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Steps) != len(steps) || got.WindowWidth != 390 || strings.TrimSpace(got.Text) != confirmation {
				t.Fatalf("unexpected page at %dpx: %q, steps=%+v", got.WindowWidth, got.Text, got.Steps)
			}
			for i, step := range got.Steps {
				if !step.OK {
					t.Fatalf("step %d: %s", i+1, step.Note)
				}
			}
			if attempts.Load() != 1 || len(inbox) != tc.wantRecords {
				t.Fatalf("recipient got %d attempts, recorded %d bookings, want one attempt and %d bookings", attempts.Load(), len(inbox), tc.wantRecords)
			}
			t.Logf("%dpx: %q, recipient status %d, confirmed bookings %d", got.WindowWidth, got.Text, tc.status, len(inbox))
			if len(inbox) == 1 {
				booking := <-inbox
				want := url.Values{"day": {"thu"}, "marker": {probe}}
				if booking.Encode() != want.Encode() {
					t.Fatalf("the owner's saved booking is %q, want %q", booking, want)
				}
			}
		})
	}
}
