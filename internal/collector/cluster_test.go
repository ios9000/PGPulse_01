package collector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/cluster/etcd"
	"github.com/ios9000/PGPulse_01/internal/cluster/patroni"
)

type fakeETCD struct {
	members []etcd.ETCDMember
	err     error
}

func (f *fakeETCD) GetMembers(context.Context) ([]etcd.ETCDMember, error) { return f.members, f.err }

func (f *fakeETCD) GetEndpointHealth(context.Context) (map[string]bool, error) {
	return nil, etcd.ErrETCDNotConfigured
}

func TestClusterCollector_ETCDLeaderCount(t *testing.T) {
	leader, follower := etcd.ETCDMember{ID: "1", IsLeader: true}, etcd.ETCDMember{ID: "2"}
	unknown := fmt.Errorf("%w: reason", etcd.ErrLeaderUnknown)

	provider := &fakeETCD{}
	var log bytes.Buffer
	c := NewClusterCollector("pg-01", &patroni.NoOpProvider{}, provider, slog.New(slog.NewTextHandler(&log, nil)))

	steps := []struct {
		name     string
		members  []etcd.ETCDMember
		err      error
		want     string // points as metric=value
		warnings int    // in total
	}{
		{"leader", []etcd.ETCDMember{leader, follower}, nil, "cluster.etcd.member_count=2 cluster.etcd.leader_count=1", 0},
		{"no leader", []etcd.ETCDMember{follower}, nil, "cluster.etcd.member_count=1 cluster.etcd.leader_count=0", 0},
		// Not knowing is not the same as having no leader, so no value at all.
		{"unknown", []etcd.ETCDMember{follower, follower}, unknown, "cluster.etcd.member_count=2", 1},
		{"still unknown", []etcd.ETCDMember{follower, follower}, unknown, "cluster.etcd.member_count=2", 1},
		{"known again", []etcd.ETCDMember{leader}, nil, "cluster.etcd.member_count=1 cluster.etcd.leader_count=1", 1},
		{"unknown again", []etcd.ETCDMember{leader}, unknown, "cluster.etcd.member_count=1", 2},
		{"unavailable", nil, errors.New("down"), "", 3},
	}
	for _, s := range steps {
		provider.members, provider.err = s.members, s.err
		points, err := c.Collect(context.Background(), nil, InstanceContext{})
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		var got []string
		for _, p := range points {
			got = append(got, fmt.Sprintf("%s=%g", p.Metric, p.Value))
		}
		if strings.Join(got, " ") != s.want {
			t.Errorf("%s: points = %v, want %s", s.name, got, s.want)
		}
		if n := strings.Count(log.String(), "level=WARN"); n != s.warnings {
			t.Errorf("%s: %d warnings in total, want %d", s.name, n, s.warnings)
		}
	}
}
