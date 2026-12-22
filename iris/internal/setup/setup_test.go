package setup

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
)

// A model the provider has removed doesn't stop Iris from starting; the
// check runs again before each request and says what is wrong.
func TestMissingModelStillStarts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[]}`) }))
	defer srv.Close()
	cfg := config.Default()
	cfg.LLM.BaseURL, cfg.LLM.ScoreModel, cfg.LLM.SteerModel = srv.URL, "gone/model:free", "gone/model:free"
	path := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"keys":{"openrouter":["test-key-0123456789"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	reg, loader := Keys(&cfg, path, log)
	loader.Start(context.Background())
	if !reg.HasUsable("openrouter") {
		t.Fatal("the test key didn't load")
	}
	m, _, err := ModelWithLog(context.Background(), &cfg, reg, log)
	if err != nil || m == nil {
		t.Fatal(err)
	}
	if err := m.(llm.Preparer).Prepare(context.Background()); err == nil {
		t.Fatal("the check must still fail before a request")
	}
}
