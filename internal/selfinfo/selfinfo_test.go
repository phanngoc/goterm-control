package selfinfo

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandlerAnswersThisMachineOnly(t *testing.T) {
	for _, local := range []bool{true, false} {
		w := httptest.NewRecorder()
		Handler(func(*http.Request) bool { return local })(w, httptest.NewRequest("GET", Path, nil))
		var i Info
		_ = json.Unmarshal(w.Body.Bytes(), &i)
		if (w.Code == 200) != local || (i.PID > 0) != local {
			t.Errorf("local=%v: %d %s", local, w.Code, w.Body)
		}
	}
}
