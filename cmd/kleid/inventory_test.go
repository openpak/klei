package main

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
)

type fakeEventsClient struct {
	accountv1.EventsClient
	total uint64
}

func (f *fakeEventsClient) PollEvents(_ context.Context, req *accountv1.PollEventsRequest, _ ...grpc.CallOption) (*accountv1.PollEventsResponse, error) {
	limit := uint64(req.GetLimit())
	if limit == 0 || limit > 1000 {
		limit = 1000
	}
	since := req.GetSinceVersion()
	resp := &accountv1.PollEventsResponse{}
	for v := since + 1; v <= f.total && uint64(len(resp.Events)) < limit; v++ {
		resp.Events = append(resp.Events, &accountv1.InvalidationEvent{Version: v})
		resp.MaxVersion = v
	}
	// Mirror account core's Poll clamp: MaxVersion = max(MaxVersion, sinceVersion).
	if resp.MaxVersion < since {
		resp.MaxVersion = since
	}
	return resp, nil
}

func TestHeadVersionWalksToRealHighWaterMark(t *testing.T) {
	got, err := headVersion(context.Background(), &fakeEventsClient{total: 2345})
	if err != nil {
		t.Fatal(err)
	}
	if got != 2345 {
		t.Fatalf("headVersion = %d, want 2345", got)
	}
}
