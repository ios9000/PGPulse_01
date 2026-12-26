package patroni

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The files in testdata are GET /cluster answers recorded from Patroni 3.2.2,
// 4.1.6 and 5.0.0: a leader and a streaming replica tagged "clonefrom: true".
func TestRESTProvider_GetClusterState_RecordedAnswers(t *testing.T) {
	files, err := filepath.Glob("testdata/cluster-*.json")
	if err != nil || len(files) != 3 {
		t.Fatalf("recorded answers = %v, %v", files, err)
	}
	want := &ClusterState{ClusterName: "pgpulse-demo", Members: []ClusterMember{
		{Name: "pg-01", Host: "127.0.0.1", Port: 15431, Role: "leader", State: "running", Timeline: 1},
		{Name: "pg-02", Host: "127.0.0.1", Port: 15432, Role: "replica", State: "streaming", Timeline: 1,
			Tags: map[string]string{"clonefrom": "true"}},
	}}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			srv := newPatroniServer(t, map[string]route{"/cluster": {http.StatusOK, string(body)}})
			got, err := NewRESTProvider(srv.URL).GetClusterState(context.Background())
			if err != nil {
				t.Fatalf("GetClusterState: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("state = %+v\nwant    %+v", got, want)
			}
		})
	}
}

func TestRESTProvider_GetClusterState_TagTypes(t *testing.T) {
	body := `{"scope": "s", "members": [
		{"name": "a", "tags": {"nofailover": true, "noloadbalance": false, "failover_priority": 2, "dc": "east", "extra": {"k": 1}, "empty": null}},
		{"name": "b", "tags": null},
		{"name": "c"}]}`
	srv := newPatroniServer(t, map[string]route{"/cluster": {http.StatusOK, body}})
	got, err := NewRESTProvider(srv.URL).GetClusterState(context.Background())
	if err != nil {
		t.Fatalf("GetClusterState: %v", err)
	}
	want := map[string]string{"nofailover": "true", "noloadbalance": "false", "failover_priority": "2",
		"dc": "east", "extra": `{"k": 1}`, "empty": ""}
	if !reflect.DeepEqual(got.Members[0].Tags, want) {
		t.Errorf("tags = %v, want %v", got.Members[0].Tags, want)
	}
	for _, m := range got.Members[1:] {
		if m.Tags != nil {
			t.Errorf("member %s: tags = %v, want nil", m.Name, m.Tags)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNewProvider_UsesHTTPClient(t *testing.T) {
	used := false
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		used = true
		return nil, http.ErrServerClosed
	})}
	p := NewProvider(PatroniConfig{PatroniURL: "https://10.20.0.11:8008", HTTPClient: client})
	if _, err := p.GetClusterState(context.Background()); err == nil {
		t.Error("no error")
	}
	if !used {
		t.Error("the given HTTP client was not used")
	}
}
