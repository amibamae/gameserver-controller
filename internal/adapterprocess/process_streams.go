package adapterprocess

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

const maxLocalStreamTransfers = 64

var errProcessStreamScope = errors.New("invalid streamed adapter invocation scope")

func optionalStreamSession(root string) (*localStreamSession, error) {
	if root == "" {
		return nil, nil
	}
	if !supportsLocalStreamTransport() {
		return nil, errors.New("local-unix-stream-v1 requires a Linux adapter host")
	}
	return newLocalStreamSession(root)
}

func closeStreamSession(streams *localStreamSession) {
	if streams != nil {
		streams.Close()
	}
}

// invokeStreamed reserves the control channel and the socket endpoint for the
// same invocation. Process serializes calls through stream completion.
func (p *child) invokeStreamed(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if !p.streamReady {
		return adapter.InvokeResponse{}, errors.New("stream transfers are not supported by this process transport")
	}
	if ctx == nil {
		return adapter.InvokeResponse{}, errProcessStreamScope
	}
	callContext, cancel := context.WithDeadline(ctx, request.Params.RequestContext.Deadline)
	defer cancel()
	endpoints, err := processStreamEndpoints(p.descriptor, request)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	call, err := p.streams.Begin(callContext, endpoints)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	return p.invokeWithStreamCall(callContext, request, call)
}

func (p *child) invokeWithStreamCall(ctx context.Context, request adapter.InvokeRequest, call *localStreamCall) (adapter.InvokeResponse, error) {
	response, err := p.invokeRPC(ctx, request)
	if err != nil {
		_, _ = call.Finish(false)
		if errors.Is(err, ErrProcessFailed) {
			return adapter.InvokeResponse{}, err
		}
		return adapter.InvokeResponse{}, errors.New("streamed adapter invocation failed")
	}
	capability := request.Params.Capability
	required := requiresCompletedLocalStreams(capability, response.Result)
	// These counts describe the controller's socket I/O. The adapter reports
	// the application outcome, and Serve checks the adapter's source EOF.
	counts, finishErr := call.Finish(required)
	if required && (finishErr != nil || !processStreamResultMatches(capability, response.Result.Output, counts)) {
		p.markFailed(errors.New("adapter did not complete the exact bounded streams"))
		return adapter.InvokeResponse{}, p.failed
	}
	return response, nil
}

func processStreamEndpoints(descriptor adapter.Descriptor, request adapter.InvokeRequest) ([]streamEndpoint, error) {
	params, c := request.Params, request.Params.RequestContext
	direction := processStreamDirection(params.Capability)
	if !validProcessStreamScope(request, c) || !processCapabilityDeclaresStream(descriptor, params.Capability, direction) {
		return nil, errProcessStreamScope
	}
	sizes, err := processStreamSizes(params)
	if err != nil || len(sizes) != len(c.StreamTransfers) {
		return nil, errors.New("transfers do not match the exact streamed capability input")
	}
	now := time.Now()
	if params.Capability == "game.backup.capture" {
		limit := now.Add(5 * time.Minute)
		if limit.Before(c.Deadline) {
			c.Deadline = limit
		}
	}
	if !validProcessStreamReferences(c, direction, sizes, now) {
		return nil, errors.New("invalid transient stream references for this invocation")
	}
	return bindProcessEndpoints(c, sizes)
}

func validProcessStreamScope(request adapter.InvokeRequest, c adapter.RequestContext) bool {
	return c.OperationID != "" && c.StepID != "" && c.EnvironmentID != "" && validProcessStreamRequest(request, c)
}

func validProcessStreamRequest(request adapter.InvokeRequest, c adapter.RequestContext) bool {
	return c.RequestID != "" && c.RequestID == request.ID && !c.Deadline.IsZero() && len(c.StreamTransfers) <= maxLocalStreamTransfers
}

func processCapabilityDeclaresStream(descriptor adapter.Descriptor, capability, direction string) bool {
	if direction == "" {
		return false
	}
	for _, row := range descriptor.Capabilities {
		if row.Name == capability {
			return adapter.CapabilityStreamDirection(row) == direction
		}
	}
	return false
}

func processStreamDirection(capability string) string {
	return adapter.StandardStreamDirection(capability)
}

func validProcessStreamReferences(c adapter.RequestContext, direction string, sizes []int64, now time.Time) bool {
	seen := make(map[string]struct{}, len(c.StreamTransfers))
	for index, reference := range c.StreamTransfers {
		if !validProcessStreamReference(reference, c.Deadline, direction, sizes[index], now) {
			return false
		}
		if _, duplicate := seen[reference.TransferID]; duplicate {
			return false
		}
		seen[reference.TransferID] = struct{}{}
	}
	return true
}

func validProcessStreamReference(reference capturestream.Reference, deadline time.Time, direction string, size int64, now time.Time) bool {
	if !validLocalTransferID(reference.TransferID) || reference.Direction != direction || reference.MaximumBytes < 1 || size > reference.MaximumBytes {
		return false
	}
	return reference.ExpiresAt.After(now) && !reference.ExpiresAt.After(deadline)
}

func bindProcessEndpoints(c adapter.RequestContext, sizes []int64) ([]streamEndpoint, error) {
	endpoints := make([]streamEndpoint, len(sizes))
	for index, reference := range c.StreamTransfers {
		endpoint, err := bindProcessEndpoint(c, reference, sizes[index])
		if err != nil {
			return nil, errors.New("controller stream endpoint is unavailable")
		}
		endpoints[index] = endpoint
	}
	return endpoints, nil
}

// Keep the underlying closer available for an aborted socket transfer.
// Successful transfers still leave normal closing and verification to the
// workflow that supplied the streams.
func bindProcessEndpoint(c adapter.RequestContext, ref capturestream.Reference, expected int64) (streamEndpoint, error) {
	endpoint := streamEndpoint{reference: ref, expectedBytes: expected}
	if ref.Direction == streamToAdapter {
		source, err := c.OpenStream(ref.TransferID)
		if err != nil {
			return streamEndpoint{}, err
		}
		endpoint.source = source
		endpoint.abort = func() { _ = source.Close() }
		return endpoint, nil
	}
	destination, err := c.CreateStream(ref.TransferID)
	if err != nil {
		return streamEndpoint{}, err
	}
	endpoint.destination = destination
	endpoint.abort = func() { _ = destination.Close() }
	return endpoint, nil
}

type processStreamObject struct {
	Reference map[string]string `json:"object_ref"`
	Size      *int64            `json:"size_bytes"`
}

type processStreamManifest struct {
	Objects []processStreamObject `json:"objects"`
}

type processManifestStreamInput struct {
	Manifest     processStreamManifest `json:"manifest"`
	SourceBackup struct {
		OperationData struct {
			Manifest processStreamManifest `json:"manifest"`
		} `json:"operation_data"`
	} `json:"source_backup"`
	ObjectStreams []processStreamObject `json:"object_streams"`
}

func processStreamSizes(params adapter.InvokeParams) ([]int64, error) {
	switch params.Capability {
	case "game.backup.capture":
		return []int64{-1}, nil // the completed capture must report its exact EOF count
	case "storage.object.put", "storage.object.get":
		return processStorageStreamSize(params.Input)
	case "game.backup.validate", "game.restore", "game.migrate":
		return processManifestStreamSizes(params.Capability, params.Input)
	default:
		return nil, errProcessStreamScope
	}
}

func processStorageStreamSize(raw json.RawMessage) ([]int64, error) {
	var input struct {
		Size *int64 `json:"expected_size_bytes"`
	}
	if json.Unmarshal(raw, &input) != nil || input.Size == nil || *input.Size < 0 {
		return nil, errors.New("storage input has no exact stream size")
	}
	return []int64{*input.Size}, nil
}

func processManifestStreamSizes(capability string, raw json.RawMessage) ([]int64, error) {
	var input processManifestStreamInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, errors.New("streamed manifest input is invalid")
	}
	manifest := input.Manifest
	if capability != "game.backup.validate" {
		manifest = input.SourceBackup.OperationData.Manifest
	}
	return matchProcessManifestStreams(manifest.Objects, input.ObjectStreams)
}

func matchProcessManifestStreams(objects, streams []processStreamObject) ([]int64, error) {
	if len(objects) == 0 || len(objects) != len(streams) {
		return nil, errors.New("stream list does not cover the exact backup objects")
	}
	sizes := make([]int64, len(objects))
	for index, object := range objects {
		if object.Size == nil || *object.Size < 0 || len(object.Reference) == 0 || !maps.Equal(object.Reference, streams[index].Reference) {
			return nil, errors.New("stream is not bound to its exact manifest object and size")
		}
		sizes[index] = *object.Size
	}
	return sizes, nil
}

func processStreamResultMatches(capability string, raw json.RawMessage, measured []int64) bool {
	var result struct {
		CaptureSize *int64 `json:"size_bytes"`
		PutSize     *int64 `json:"bytes_received"`
		GetSize     *int64 `json:"bytes_sent"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return false
	}
	switch capability {
	case "game.backup.capture":
		return matchesMeasuredStreamSize(measured, result.CaptureSize)
	case "storage.object.put":
		return matchesMeasuredStreamSize(measured, result.PutSize)
	case "storage.object.get":
		return matchesMeasuredStreamSize(measured, result.GetSize)
	default:
		return true
	}
}

func matchesMeasuredStreamSize(measured []int64, size *int64) bool {
	return len(measured) == 1 && size != nil && measured[0] == *size
}

// refuseUsedBy keeps the transfer IDs of an earlier session refused until
// their original expiry, so that a relaunch cannot make one usable again.
func (s *localStreamSession) refuseUsedBy(previous *localStreamSession) {
	if s == nil || previous == nil {
		return
	}
	previous.mu.Lock()
	used := maps.Clone(previous.used)
	previous.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.used, used)
}
