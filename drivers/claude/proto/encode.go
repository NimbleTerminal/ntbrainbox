// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package proto

import "encoding/json"

// The functions in this file build the lines a host writes to the CLI's
// stdin. Each returns one complete line, newline included. The CLI exits on a
// stdin line that is not valid JSON, so nothing else may be written there.

// EncodeUserTurn builds a user message with the given text.
func EncodeUserTurn(text string) []byte {
	return encodeLine(map[string]any{
		"type":    TypeUser,
		"message": map[string]any{"role": "user", "content": text},
	})
}

// EncodeInterrupt builds a control request that stops the running turn. The
// CLI answers with a [ControlResponse] carrying requestID, ends the turn with
// a [Result], and stays alive for the next turn.
func EncodeInterrupt(requestID string) []byte {
	return encodeLine(map[string]any{
		"type":       TypeControlRequest,
		"request_id": requestID,
		"request":    map[string]any{"subtype": SubtypeInterrupt},
	})
}

// EncodeInitialize builds the control request the official SDKs send before
// anything else. The CLI answers with a control response.
func EncodeInitialize(requestID string) []byte {
	return encodeLine(map[string]any{
		"type":       TypeControlRequest,
		"request_id": requestID,
		"request":    map[string]any{"subtype": "initialize", "hooks": nil},
	})
}

func permissionResponse(requestID string, body map[string]any) []byte {
	return encodeLine(map[string]any{
		"type": TypeControlResponse,
		"response": map[string]any{
			"subtype":    SubtypeSuccess,
			"request_id": requestID,
			"response":   body,
		},
	})
}

// EncodePermissionAllow answers a can_use_tool request by letting the call
// run with the given input. The CLI requires the input on every allow, so
// pass the request's own input to run the call unchanged.
func EncodePermissionAllow(requestID string, input json.RawMessage) []byte {
	if len(input) == 0 || !json.Valid(input) {
		input = json.RawMessage(`{}`)
	}
	return permissionResponse(requestID, map[string]any{"behavior": "allow", "updatedInput": input})
}

// EncodePermissionDeny answers a can_use_tool request by refusing the call.
// message is shown to the model as the reason.
func EncodePermissionDeny(requestID, message string) []byte {
	if message == "" {
		message = "The user declined this action."
	}
	return permissionResponse(requestID, map[string]any{"behavior": "deny", "message": message})
}

// EncodeMCPResponse answers an mcp_message control request with the MCP
// server's JSON-RPC reply. For a JSON-RPC notification, which has no reply,
// pass nil.
func EncodeMCPResponse(requestID string, jsonrpc json.RawMessage) []byte {
	if len(jsonrpc) == 0 || !json.Valid(jsonrpc) {
		jsonrpc = json.RawMessage(`{"jsonrpc":"2.0","result":{}}`)
	}
	return encodeLine(map[string]any{
		"type": TypeControlResponse,
		"response": map[string]any{
			"subtype":    SubtypeSuccess,
			"request_id": requestID,
			"response":   map[string]any{"mcp_response": jsonrpc},
		},
	})
}

// EncodeControlError refuses a control request from the CLI.
func EncodeControlError(requestID, message string) []byte {
	return encodeLine(map[string]any{
		"type": TypeControlResponse,
		"response": map[string]any{
			"subtype":    SubtypeError,
			"request_id": requestID,
			"error":      message,
		},
	})
}

func encodeLine(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		// Unreachable: every value built above is a map of strings and
		// validated raw JSON.
		panic("proto: encode: " + err.Error())
	}
	return append(b, '\n')
}
