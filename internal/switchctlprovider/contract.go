package switchctlprovider

import (
	"context"
	"encoding/json"
	"slices"
)

type deviceRow struct {
	Brand    *string `json:"brand"`
	Model    *string `json:"model"`
	Hardware *string `json:"hardware"`
	Firmware *string `json:"firmware"`
	Boot     *string `json:"boot"`
}

type vlanRow struct {
	VID      int64    `json:"vlan_id"`
	Name     *string  `json:"name"`
	Tagged   []string `json:"tagged_ports"`
	Untagged []string `json:"untagged_ports"`
}

type interfaceRow struct {
	Port        string  `json:"port"`
	PVID        *int64  `json:"pvid"`
	Description *string `json:"description"`
	Enabled     *bool   `json:"enabled"`
	LinkUp      *bool   `json:"link_up"`
	Admission   *string `json:"admission"`
}

type lagRow struct {
	ID      string   `json:"lag_id"`
	Members []string `json:"members"`
	Mode    *string  `json:"mode"`
}

func validVID(id int64) bool { return id >= 1 && id <= 4094 }

func (v vlanRow) valid() bool {
	return validVID(v.VID) && v.Name != nil && validPortList(v.Tagged) && validPortList(v.Untagged)
}

func (p interfaceRow) valid() bool {
	return p.Port != ""
}

func (l lagRow) valid() bool {
	return l.ID != "" && validPortList(l.Members)
}

func validPortList(ports []string) bool {
	if ports == nil {
		return false
	}
	seen := make(map[string]bool, len(ports))
	for _, port := range ports {
		if port == "" || seen[port] {
			return false
		}
		seen[port] = true
	}
	return true
}

func inventoryRows[T interface{ valid() bool }](ctx context.Context, c *client, kind string) ([]T, error) {
	var rows []T
	if err := c.call(ctx, kind, nil, &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !row.valid() {
			return nil, invalidResponse(kind)
		}
	}
	return rows, nil
}

type vlanFields struct {
	VID      int64     `json:"vlan_id"`
	Name     *string   `json:"name,omitempty"`
	Tagged   *[]string `json:"tagged_ports,omitempty"`
	Untagged *[]string `json:"untagged_ports,omitempty"`
}

type interfaceFields struct {
	Port        string  `json:"port"`
	PVID        *int64  `json:"pvid,omitempty"`
	Description *string `json:"description,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
	Admission   *string `json:"admission,omitempty"`
}

type mutation struct {
	Version   int              `json:"api_version"`
	Resource  string           `json:"resource"`
	Action    string           `json:"action"`
	VLAN      *vlanFields      `json:"vlan,omitempty"`
	Interface *interfaceFields `json:"interface,omitempty"`
}

func vlanMutation(action string, fields vlanFields) mutation {
	return mutation{Version: apiVersion, Resource: "vlan", Action: action, VLAN: &fields}
}

func interfaceMutation(fields interfaceFields) mutation {
	return mutation{Version: apiVersion, Resource: "interface", Action: "update", Interface: &fields}
}

type mutationResult[T any] struct {
	Before, After *T
}

func mutate[T interface {
	valid() bool
	matches(mutation, bool) bool
}](ctx context.Context, c *client, operation string, input mutation) (mutationResult[T], error) {
	var wire struct {
		Changed *bool           `json:"changed"`
		Before  json.RawMessage `json:"before"`
		After   json.RawMessage `json:"after"`
	}
	var result mutationResult[T]
	if err := c.call(ctx, operation, &input, &wire); err != nil {
		return result, err
	}
	if wire.Changed == nil || wire.Before == nil || wire.After == nil ||
		json.Unmarshal(wire.Before, &result.Before) != nil || json.Unmarshal(wire.After, &result.After) != nil {
		return result, invalidResponse(operation)
	}
	if (input.Action == "create" && result.Before != nil) ||
		(input.Action == "update" && result.Before == nil) ||
		((input.Action == "delete") != (result.After == nil)) ||
		(result.Before != nil && (!(*result.Before).valid() || !(*result.Before).matches(input, false))) ||
		(result.After != nil && (!(*result.After).valid() || !(*result.After).matches(input, true))) {
		return result, invalidResponse(operation)
	}
	return result, nil
}

func (v vlanRow) matches(input mutation, after bool) bool {
	fields := input.VLAN
	return fields != nil && v.VID == fields.VID && (!after ||
		(matchesField(fields.Name, v.Name) && matchesPorts(fields.Tagged, v.Tagged) && matchesPorts(fields.Untagged, v.Untagged)))
}

func (p interfaceRow) matches(input mutation, after bool) bool {
	fields := input.Interface
	return fields != nil && p.Port == fields.Port && (!after ||
		(matchesField(fields.PVID, p.PVID) && matchesField(fields.Description, p.Description) &&
			matchesField(fields.Enabled, p.Enabled) && matchesField(fields.Admission, p.Admission)))
}

func matchesField[T comparable](desired, observed *T) bool {
	return desired == nil || (observed != nil && *desired == *observed)
}

func matchesPorts(desired *[]string, observed []string) bool {
	if desired == nil {
		return true
	}
	return slices.Equal(slices.Sorted(slices.Values(*desired)), slices.Sorted(slices.Values(observed)))
}
