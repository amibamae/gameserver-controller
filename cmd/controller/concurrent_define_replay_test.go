package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/config"
)

const concurrentDefineRequests = 8

func TestRunningControllerReusesOneOperationForConcurrentDefineRetries(t *testing.T) {
	value, path := servingConfig(t)
	database := value.Controller.StateStore.Path
	secret := issueTestKey(t, database).Secret

	operationID := runConcurrentDefineRetries(t, value, path, secret)
	operations := storedBucket(t, database, "operations")
	if len(operations) != 1 || operations[operationID] == "" {
		t.Fatalf("durable operations = %d; want only the accepted operation %q", len(operations), operationID)
	}
	for _, bucket := range []string{"idempotency", "logical_servers"} {
		if count := len(storedBucket(t, database, bucket)); count != 1 {
			t.Fatalf("durable %s records = %d, want 1", bucket, count)
		}
	}
}

func runConcurrentDefineRetries(t *testing.T, value config.Config, path, secret string) string {
	t.Helper()
	client, base, stop := startDefineRetentionController(t, value, path)
	defer stop()
	getUntilReachable(t, client, base+"/v1/servers/server-1", secret)

	start := make(chan struct{})
	replies := make(chan concurrentDefineReply, concurrentDefineRequests)
	for range concurrentDefineRequests {
		go func() {
			<-start
			replies <- concurrentDefine(t, client, base, secret)
		}()
	}
	close(start)

	var location string
	for range concurrentDefineRequests {
		reply := <-replies
		if reply.err != nil {
			t.Error(reply.err)
			continue
		}
		if location == "" {
			location = reply.location
		}
		if reply.location != location {
			t.Errorf("retry location = %q, want %q", reply.location, location)
		}
	}
	if t.Failed() || location == "" {
		t.FailNow()
	}
	return pollUntilSucceeded(t, client, base+location, secret).OperationID
}

type concurrentDefineReply struct {
	location string
	err      error
}

func concurrentDefine(t *testing.T, client *http.Client, base, secret string) concurrentDefineReply {
	t.Helper()
	response, err := postReplayDefinition(t, client, base, secret, restartDefinition)
	if err != nil {
		return concurrentDefineReply{err: err}
	}
	defer closeReplayBody(t, response)
	location := response.Header.Get("Location")
	id, ok := strings.CutPrefix(location, "/v1/operations/")
	if response.StatusCode != http.StatusAccepted || !ok || id == "" {
		return concurrentDefineReply{err: fmt.Errorf("concurrent define = HTTP %d Location %q, want HTTP 202 with an operation location", response.StatusCode, location)}
	}
	return concurrentDefineReply{location: location}
}
