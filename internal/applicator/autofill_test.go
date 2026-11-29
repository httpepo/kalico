package applicator

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// Lever parses the uploaded resume and fills the e-mail while Kalico is still
// typing it: the keys left then land after the full address
// ("ana@souza.devdev"). Seen on the Eleks form on 29/11/2026.
const autofillMidTypingPage = `<!doctype html><html><body><form>
<label for="email">Email ✱</label><input id="email" name="email" type="email">
</form><script>
let filled = false;
document.getElementById('email').addEventListener('input', (e) => {
  if (!filled && e.target.value.length === 10) { filled = true; e.target.value = 'ana@souza.dev'; }
});
</script></body></html>`

func TestTypedFieldSurvivesAutofillMidTyping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, autofillMidTypingPage)
	}))
	defer srv.Close()
	b, err := Launch(LaunchOptions{Bin: chromeBin(t), ProfileDir: filepath.Join(t.TempDir(), "profile"), Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.StealthPage()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	page = page.Context(ctx)
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatal(err)
	}
	if err := page.WaitLoad(); err != nil {
		t.Fatal(err)
	}
	fields, err := Discover(page)
	if err != nil || len(fields) != 1 {
		t.Fatalf("fields = %+v, err = %v", fields, err)
	}
	a := Answer{Field: fields[0], Kind: KindEmail, Value: "ana@souza.dev", Source: "cv", Confidence: 1}
	if err := Fill(ctx, page, Human{Fast: true}, a, ""); err != nil {
		t.Fatal(err)
	}
	el, err := element(page, fields[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := el.Property("value"); got.Str() != "ana@souza.dev" {
		t.Errorf("e-mail = %q, want %q", got.Str(), "ana@souza.dev")
	}
}
