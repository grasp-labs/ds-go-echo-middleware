package awsidentity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const issuer = "https://auth.grasp-daas.com"

// fakeSTS issues a token per call, good for ttl.
type fakeSTS struct {
	ttl   time.Duration
	err   error
	calls []*sts.GetWebIdentityTokenInput
}

func (f *fakeSTS) GetWebIdentityToken(_ context.Context, in *sts.GetWebIdentityTokenInput, _ ...func(*sts.Options)) (*sts.GetWebIdentityTokenOutput, error) {
	f.calls = append(f.calls, in)
	if f.err != nil {
		return nil, f.err
	}
	return &sts.GetWebIdentityTokenOutput{
		WebIdentityToken: aws.String("token-" + in.Audience[0]),
		Expiration:       aws.Time(time.Now().Add(f.ttl)),
	}, nil
}

func TestAssertion_IsIssuedForTheIdP(t *testing.T) {
	api := &fakeSTS{ttl: 5 * time.Minute}
	got, err := newSource(api).assertion(context.Background(), issuer)
	require.NoError(t, err)
	assert.Equal(t, "token-"+issuer, got)

	require.Len(t, api.calls, 1)
	assert.Equal(t, []string{issuer}, api.calls[0].Audience)
	assert.Equal(t, "ES384", *api.calls[0].SigningAlgorithm)
	assert.EqualValues(t, 300, *api.calls[0].DurationSeconds)
}

func TestAssertion_IsReusedUntilNearExpiry(t *testing.T) {
	for name, tc := range map[string]struct {
		ttl   time.Duration
		calls int
	}{
		"fresh":       {5 * time.Minute, 1},
		"near expiry": {20 * time.Second, 2},
	} {
		t.Run(name, func(t *testing.T) {
			api := &fakeSTS{ttl: tc.ttl}
			s := newSource(api)
			for range 2 {
				_, err := s.assertion(context.Background(), issuer)
				require.NoError(t, err)
			}
			assert.Len(t, api.calls, tc.calls)
		})
	}
}

func TestAssertion_FailsWithSTS(t *testing.T) {
	_, err := newSource(&fakeSTS{err: errors.New("AccessDenied")}).assertion(context.Background(), issuer)
	assert.ErrorContains(t, err, "AccessDenied")
}

func TestAssertion_AWaiterCanGiveUp(t *testing.T) {
	s := newSource(&fakeSTS{ttl: 5 * time.Minute})
	s.turn <- struct{}{} // another caller is asking STS
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := s.assertion(ctx, issuer)
	assert.ErrorIs(t, err, context.Canceled)
}
