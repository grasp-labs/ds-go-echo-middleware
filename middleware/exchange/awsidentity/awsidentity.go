// Package awsidentity proves which AWS workload a service is. STS signs a JWT
// for the role the service runs as (outbound identity federation), and the IdP
// takes it as the service's client assertion: identity-server's
// Token-Exchange-Contract §2.3.
package awsidentity

import (
	"context"
	"errors"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/exchange"
)

const (
	// The IdP takes ES384 or RS256, and no assertion that lives longer.
	algorithm = "ES384"
	lifetime  = 5 * time.Minute

	// A token is reused until reuseMargin before it expires.
	reuseMargin = 30 * time.Second
)

type tokenAPI interface {
	GetWebIdentityToken(context.Context, *sts.GetWebIdentityTokenInput, ...func(*sts.Options)) (*sts.GetWebIdentityTokenOutput, error)
}

// Assertion returns the assertion source for exchange.New. cfg's credentials
// are those of the role the IdP knows the service by, which needs
// sts:GetWebIdentityToken for the IdP's issuer.
func Assertion(cfg aws.Config) exchange.Assertion {
	return newSource(sts.NewFromConfig(cfg)).assertion
}

type source struct {
	api tokenAPI

	turn   chan struct{}    // held by the one caller reading or asking STS
	tokens map[string]token // by audience
}

type token struct {
	jwt   string
	until time.Time
}

func newSource(api tokenAPI) *source {
	return &source{api: api, turn: make(chan struct{}, 1), tokens: map[string]token{}}
}

// assertion asks STS one caller at a time: the rest wait for that token, and
// each can give up.
func (s *source) assertion(ctx context.Context, audience string) (string, error) {
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if t, ok := s.tokens[audience]; ok && time.Now().Before(t.until) {
		return t.jwt, nil
	}
	out, err := s.api.GetWebIdentityToken(ctx, &sts.GetWebIdentityTokenInput{
		Audience:         []string{audience},
		SigningAlgorithm: aws.String(algorithm),
		DurationSeconds:  aws.Int32(int32(lifetime.Seconds())),
	})
	if err != nil {
		return "", err
	}
	if out.WebIdentityToken == nil || out.Expiration == nil {
		return "", errors.New("awsidentity: STS returned no token")
	}
	s.tokens[audience] = token{jwt: *out.WebIdentityToken, until: out.Expiration.Add(-reuseMargin)}
	return *out.WebIdentityToken, nil
}
