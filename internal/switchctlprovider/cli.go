package switchctlprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"
)

const apiVersion = 1
const operationTimeout = 2 * time.Minute

type client struct {
	executable string
	host       string
	username   string
	allowHTTP  bool
	// Serialize sessions for this provider instance. The CLI retains its
	// native inter-process write guards for other clients of the switch.
	initSlot sync.Once
	slot     chan struct{}
}

type apiError struct {
	code   string
	detail string
}

func (e *apiError) Error() string { return e.code + ": " + e.detail }

var errOperationNotStarted = &apiError{"unavailable", "The switchctl operation was canceled or reached its deadline before starting."}

// Never forward subprocess output to Terraform, including free-form error
// messages. Only known error codes may influence the diagnostics.
func contractError(code string) *apiError {
	switch code {
	case "invalid_request":
		return &apiError{code, "Check the requested values, switch configuration, and SWITCHCTL_PASSWORD environment variable."}
	case "not_found":
		return &apiError{code, "The requested switch or object was not found."}
	case "unsupported":
		return &apiError{code, "The switch does not report support for this operation or requested field."}
	case "conflict":
		return &apiError{code, "A switch guard rejected the requested change. Inspect the live switch and resolve the conflict before retrying."}
	case "unavailable":
		return &apiError{code, "Check switch reachability, authentication, and switchctl availability."}
	case "apply_uncertain":
		return &apiError{code, "A switch write may have occurred. Inspect live state before retrying; import a VLAN if creation took effect."}
	default:
		return nil
	}
}

func invalidResponse(operation string) *apiError {
	if operation == "apply" {
		return contractError("apply_uncertain")
	}
	return &apiError{"invalid_response", "switchctl did not return a valid v1 response. Check the switchctl version and configuration."}
}

func (c *client) call(ctx context.Context, operation string, input *mutation, result any) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	c.initSlot.Do(func() { c.slot = make(chan struct{}, 1) })
	select {
	case c.slot <- struct{}{}:
		defer func() { <-c.slot }()
	case <-ctx.Done():
		return errOperationNotStarted
	}
	if ctx.Err() != nil {
		return errOperationNotStarted
	}

	args := []string{"api", operation}
	if operation == "apply" {
		args = append(args, "--apply")
	}
	args = append(args, "--host", c.host)
	if c.username != "" {
		args = append(args, "--username", c.username)
	}
	if c.allowHTTP {
		args = append(args, "--allow-http")
	}

	var stdin io.Reader
	if input != nil {
		body, err := json.Marshal(input)
		if err != nil {
			return contractError("invalid_request")
		}
		stdin = bytes.NewReader(body)
		args = append(args, "--input", "-")
	}

	var stdout bytes.Buffer
	cmd := exec.CommandContext(ctx, c.executable, args...)
	// Inherit SWITCHCTL_PASSWORD from the environment without reading it into
	// any provider configuration or passing it through the Terraform protocol.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, io.Discard
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return errOperationNotStarted
		}
		return &apiError{"unavailable", "Could not start switchctl. Check that the executable is installed on PATH or set an executable cli_path."}
	}
	runErr := cmd.Wait()
	if ctx.Err() != nil {
		if operation == "apply" {
			return contractError("apply_uncertain")
		}
		return &apiError{"unavailable", "The running switchctl operation was canceled or reached its deadline."}
	}

	var envelope struct {
		Version int             `json:"api_version"`
		Data    json.RawMessage `json:"data"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(stdout.Bytes(), &envelope) != nil || envelope.Version != apiVersion {
		return invalidResponse(operation)
	}
	var exit *exec.ExitError
	switch {
	case runErr == nil && envelope.Error == nil && isValue(envelope.Data):
		if err := json.Unmarshal(envelope.Data, result); err == nil {
			return nil
		}
	case errors.As(runErr, &exit) && exit.ExitCode() > 0 && envelope.Data == nil && isValue(envelope.Error):
		var failure struct {
			Code    string  `json:"code"`
			Message *string `json:"message"`
		}
		if json.Unmarshal(envelope.Error, &failure) == nil && failure.Message != nil {
			if err := contractError(failure.Code); err != nil {
				return err
			}
		}
	}
	return invalidResponse(operation)
}

func isValue(raw json.RawMessage) bool {
	return raw != nil && !bytes.Equal(raw, []byte("null"))
}
