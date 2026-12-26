package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"
)

func TestUIBridgeAutoCancelsWhenUnhandled(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer inW.Close()

	bridge := NewUIBridge(testLogger(), nil)
	client := NewClient(inW, outR, testLogger(), nil, bridge)
	client.StartReadLoop(context.Background())

	// Emit a blocking confirm request and a fire-and-forget notify request.
	go func() {
		_, _ = outW.Write([]byte(`{"type":"extension_ui_request","id":"ui-1","method":"confirm","title":"Proceed?"}` + "\n"))
		_, _ = outW.Write([]byte(`{"type":"extension_ui_request","id":"ui-2","method":"notify","message":"FYI"}` + "\n"))
		_ = outW.Close()
	}()

	rd := bufio.NewReader(inR)
	line, err := rd.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read stdin response: %v", err)
	}

	var resp UIResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Type != "extension_ui_response" || resp.ID != "ui-1" || !resp.Cancelled {
		t.Fatalf("expected auto-cancel for ui-1, got %+v", resp)
	}

	<-client.Done()
}

func TestUIBridgeDelegatesToHandlerAndCancelsOnError(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer inW.Close()

	bridge := NewUIBridge(testLogger(), func(ctx context.Context, req UIRequest) (UIResponse, error) {
		if req.ID == "ui-ok" {
			return UIResponse{Value: "option-a"}, nil
		}
		return UIResponse{}, errors.New("handler boom")
	})

	client := NewClient(inW, outR, testLogger(), nil, bridge)
	client.StartReadLoop(context.Background())

	go func() {
		_, _ = outW.Write([]byte(`{"type":"extension_ui_request","id":"ui-ok","method":"select","options":["option-a","option-b"]}` + "\n"))
		_, _ = outW.Write([]byte(`{"type":"extension_ui_request","id":"ui-err","method":"input","title":"Name?"}` + "\n"))
		_ = outW.Close()
	}()

	rd := bufio.NewReader(inR)
	got := make(map[string]UIResponse)
	doneCh := make(chan error, 1)

	go func() {
		for i := 0; i < 2; i++ {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				doneCh <- err
				return
			}
			var resp UIResponse
			if err := json.Unmarshal(line, &resp); err != nil {
				doneCh <- err
				return
			}
			got[resp.ID] = resp
		}
		doneCh <- nil
	}()

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("reading responses failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UI responses")
	}

	if r := got["ui-ok"]; r.Type != "extension_ui_response" || r.Value != "option-a" || r.Cancelled {
		t.Fatalf("unexpected ui-ok response: %+v", r)
	}
	if r := got["ui-err"]; r.Type != "extension_ui_response" || !r.Cancelled {
		t.Fatalf("expected cancelled response on handler error, got %+v", r)
	}

	<-client.Done()
}
