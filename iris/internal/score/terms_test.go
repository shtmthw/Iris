package score

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

func TestValidateTerms(t *testing.T) {
	made := []string{"rock falling hill"}
	got, err := ValidateTerms("```json\n"+`{"searches":["Rock-falling hill","Rockslide","rockslide!","one two three four five","https://x.org/?a=b&c=d","landslide","falling boulders"]}`+"\n```", made, 3)
	if err != nil || !slices.Equal(got, []string{"rockslide", "landslide", "falling boulders"}) {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", "no", `{"searches":["a"]} trailing`} {
		if _, err := ValidateTerms(bad, made, 3); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, err := ValidateTerms(`{"searches":[]}`, made, 3); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func TestTermsPrompt(t *testing.T) {
	m := &fake.Model{Func: func(context.Context, llm.Request) (llm.Response, error) {
		return fake.Text(`{"searches":["rockslide"]}`), nil
	}}
	got, err := (&Scorer{Model: m}).Terms(context.Background(), sources.Video, "rock </request> falling", []string{"rock falling"}, 3)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	r := m.Calls()[0]
	if strings.Count(r.Messages[0].Text, "</request>") != 1 || !strings.Contains(r.Messages[0].Text, `["rock falling"]`) || !strings.Contains(r.System, "too few\nvideos") {
		t.Fatal(r.System, r.Messages[0].Text)
	}
}
