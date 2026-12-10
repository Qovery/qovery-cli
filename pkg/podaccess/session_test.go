package podaccess

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExpiryWarnsAtOnceWhenFiveMinutesOrLessRemain(t *testing.T) {
	var out bytes.Buffer
	fake := &fakeClock{now: serverDate}
	d := &direct{clock: fake.clock(), notice: &notifier{w: &out}}
	cred := &credential{Deadline: serverDate.Add(4*time.Minute + 30*time.Second)}

	_, err := d.untilExpiry(context.Background(), cred, "this shell", func(context.Context) error { return nil })

	require.NoError(t, err)
	assert.Equal(t, "Direct access credential expires in 4m30s: this shell closes at 10:04:30.\n", out.String())
	require.Len(t, fake.timers, 1)
	assert.Equal(t, 4*time.Minute+30*time.Second, fake.timers[0].after)
}

func TestExpiryPastDeadlineNeverConnects(t *testing.T) {
	for _, past := range []time.Duration{0, time.Second} {
		var out bytes.Buffer
		fake := &fakeClock{now: serverDate}
		d := &direct{clock: fake.clock(), notice: &notifier{w: &out}}
		cred := &credential{Deadline: serverDate.Add(-past)}
		connected := false

		expired, err := d.untilExpiry(context.Background(), cred, "this shell", func(context.Context) error {
			connected = true
			return nil
		})

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, past)
		assert.Equal(t, reasonCredentialExpired, fb.reason, past)
		assert.True(t, fb.retry, past)
		assert.False(t, expired, past)
		assert.False(t, connected, past)
		assert.Empty(t, out.String(), past)
		assert.Empty(t, fake.timers, past)
	}
}

func TestProbeFailureCachedForTheCluster(t *testing.T) {
	now := serverDate
	issues := 0
	d := &direct{
		issue: func(context.Context, issueRequest) (*credential, error) {
			issues++
			return &credential{token: testToken}, nil
		},
		probe: func(context.Context, *credential) error { return &fallbackError{reason: reasonAPIUnreachable} },
		cache: testReachability(t, &now), clusterID: "cluster-1",
	}

	_, first := d.issueReachable(context.Background(), shellIssue())
	now = now.Add(time.Minute)
	_, second := d.issueReachable(context.Background(), shellIssue())

	var fb *fallbackError
	require.ErrorAs(t, first, &fb)
	require.ErrorAs(t, second, &fb)
	assert.Equal(t, reasonAPIUnreachable, fb.reason)
	assert.Equal(t, 1, issues)
}

func TestCachedUnreachableSkipsIssue(t *testing.T) {
	now := serverDate
	issues := 0
	d := &direct{
		issue: func(context.Context, issueRequest) (*credential, error) { issues++; return nil, nil },
		cache: testReachability(t, &now), clusterID: "cluster-1",
	}
	d.cache.remember("cluster-1", reasonTLSUntrusted)

	_, err := d.issueReachable(context.Background(), shellIssue())

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonTLSUntrusted, fb.reason)
	assert.Zero(t, issues)
}
