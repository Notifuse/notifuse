package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/service/sns"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Requirements: SEND-124.
func TestSNSSubscriptionIsRetriedForAnHour(t *testing.T) {
	subscribe := func(t *testing.T, answers ...error) ([]*sns.SubscribeInput, error) {
		service, _, client, _, _ := createMockSESService(t)
		client.EXPECT().CreateTopicWithContext(gomock.Any(), gomock.Any()).Return(&sns.CreateTopicOutput{TopicArn: aws.String("arn")}, nil)
		var inputs []*sns.SubscribeInput
		client.EXPECT().SubscribeWithContext(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, input *sns.SubscribeInput, _ ...request.Option) (*sns.SubscribeOutput, error) {
			inputs = append(inputs, input)
			return &sns.SubscribeOutput{}, answers[len(inputs)-1]
		}).Times(len(answers))
		_, err := service.CreateSNSTopic(context.Background(), getValidSESConfig(), domain.SESTopicConfig{Protocol: "https", NotificationEndpoint: "https://example.com/webhook"})
		return inputs, err
	}

	inputs, err := subscribe(t, nil)
	require.NoError(t, err)
	var policy struct {
		Healthy struct {
			MinDelay int `json:"minDelayTarget"`
			MaxDelay int `json:"maxDelayTarget"`
			Retries  int `json:"numRetries"`
			AtMin    int `json:"numMinDelayRetries"`
			AtNone   int `json:"numNoDelayRetries"`
			AtMax    int `json:"numMaxDelayRetries"`
		} `json:"healthyRetryPolicy"`
	}
	require.NoError(t, json.Unmarshal([]byte(aws.StringValue(inputs[0].Attributes["DeliveryPolicy"])), &policy))
	retries := policy.Healthy
	require.Equal(t, retries.Retries, retries.AtNone+retries.AtMin+retries.AtMax, "no retry is left to the backoff")
	seconds := retries.AtMin*retries.MinDelay + retries.AtMax*retries.MaxDelay
	assert.LessOrEqual(t, seconds, 3600, "AWS refuses a longer policy")
	assert.Greater(t, seconds, 3300)

	existing := awserr.New(sns.ErrCodeInvalidParameterException, "Subscription already exists with different attributes", nil)
	inputs, err = subscribe(t, existing, nil)
	require.NoError(t, err)
	assert.Nil(t, inputs[1].Attributes, "a subscription that exists is left as it is")
	assert.Equal(t, inputs[0].Endpoint, inputs[1].Endpoint)

	_, err = subscribe(t, errors.New("AWS is down"))
	require.Error(t, err)
}
