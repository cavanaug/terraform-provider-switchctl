package switchctlprovider

import (
	"context"
	"errors"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type vlanResource struct{ client *client }

const planPriorVLANID = "plan_prior_vlan_id"

type vlanModel struct {
	ID       types.String `tfsdk:"id"`
	VID      types.Int64  `tfsdk:"vlan_id"`
	Name     types.String `tfsdk:"name"`
	Tagged   types.Set    `tfsdk:"tagged_ports"`
	Untagged types.Set    `tfsdk:"untagged_ports"`
}

func (*vlanResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vlan"
}

func (*vlanResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Manage a VLAN and its port membership.", Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true},
		"vlan_id": schema.Int64Attribute{Required: true, Description: "802.1Q VLAN ID from 1 to 4094.",
			PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()}},
		"name":           schema.StringAttribute{Optional: true, Computed: true, Description: "VLAN name. Required for creation; omit to preserve it on an existing VLAN."},
		"tagged_ports":   schema.SetAttribute{ElementType: types.StringType, Optional: true, Computed: true, Description: "Tagged port IDs. Omit to preserve live membership or specify an empty set to clear it."},
		"untagged_ports": schema.SetAttribute{ElementType: types.StringType, Optional: true, Computed: true, Description: "Untagged port IDs. Adding a member may move its PVID on some switches."},
	}}
}

func (r *vlanResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData != nil {
		r.client = configured(req.ProviderData, &resp.Diagnostics)
	}
}

func (r *vlanResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var model vlanModel
	resp.Diagnostics.Append(req.State.Get(ctx, &model)...)
	c := configured(r.client, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := findVLAN(ctx, c, model.VID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Could not read switchctl VLANs", err.Error())
		return
	}
	if found == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, vlanState(*found))...)
}

func findVLAN(ctx context.Context, c *client, id int64) (*vlanRow, error) {
	rows, err := inventoryRows[vlanRow](ctx, c, "vlans")
	if err != nil {
		return nil, err
	}
	var found *vlanRow
	for _, row := range rows {
		if row.VID == id {
			if found != nil {
				return nil, invalidResponse("vlans")
			}
			found = &row
		}
	}
	return found, nil
}

func (r *vlanResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.client == nil {
		return
	}
	hasState := !req.State.Raw.IsNull()
	if req.Plan.Raw.IsNull() {
		if !hasState {
			return
		}
		var prior vlanModel
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		input := vlanMutation("delete", vlanFields{VID: prior.VID.ValueInt64()})
		_, err := mutate[vlanRow](ctx, r.client, "plan", input)
		previewDiagnostic("Could not preview switchctl VLAN deletion", err, &resp.Diagnostics)
		return
	}

	priorID := priorVLANID(ctx, req, resp, hasState)
	if resp.Diagnostics.HasError() || req.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	var desired vlanModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &desired)...)
	if resp.Diagnostics.HasError() || desired.VID.IsUnknown() || !desired.validateID(&resp.Diagnostics) {
		return
	}

	sameID := priorID == desired.VID.ValueInt64()
	if !hasState || !sameID {
		r.previewCreate(ctx, desired, !hasState && sameID, &resp.Diagnostics)
		return
	}
	if !desired.hasUnknown() {
		input := vlanMutation("update", desired.intent(ctx, "update", &resp.Diagnostics))
		if !resp.Diagnostics.HasError() {
			_, err := mutate[vlanRow](ctx, r.client, "plan", input)
			previewDiagnostic("Could not preview switchctl VLAN change", err, &resp.Diagnostics)
		}
	}
}

// Core replans the create half of a replacement with null prior state while
// forwarding private data from the first plan. Carry only this instance's
// prior ID; a fresh create has no marker, and a different target cannot match.
func priorVLANID(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse, hasState bool) int64 {
	if hasState {
		var prior vlanModel
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
		if resp.Diagnostics.HasError() {
			return 0
		}
		id := prior.VID.ValueInt64()
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, planPriorVLANID, strconv.AppendInt(nil, id, 10))...)
		return id
	}
	marker, diags := req.Private.GetKey(ctx, planPriorVLANID)
	resp.Diagnostics.Append(diags...)
	if len(marker) != 0 {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, planPriorVLANID, nil)...)
	}
	id, _ := strconv.ParseInt(string(marker), 10, 64)
	return id
}

func (r *vlanResource) previewCreate(ctx context.Context, desired vlanModel, sameManagedID bool, diagnostics *diag.Diagnostics) {
	var err error
	if desired.hasUnknown() {
		// The target ID is known even when the full request cannot be sent.
		found, readErr := findVLAN(ctx, r.client, desired.VID.ValueInt64())
		if readErr != nil {
			diagnostics.AddError("Could not check switchctl VLAN ID", readErr.Error())
			return
		}
		if found == nil {
			return
		}
		err = contractError("conflict")
	} else {
		input := vlanMutation("create", desired.intent(ctx, "create", diagnostics))
		if diagnostics.HasError() {
			return
		}
		_, err = mutate[vlanRow](ctx, r.client, "plan", input)
	}
	if err == nil {
		return
	}
	var failure *apiError
	if sameManagedID && errors.As(err, &failure) && failure.code == "conflict" {
		// Confirm the existing row can be deleted. The real create still
		// runs through switchctl and must find the ID free at apply time.
		input := vlanMutation("delete", vlanFields{VID: desired.VID.ValueInt64()})
		deletion, deleteErr := mutate[vlanRow](ctx, r.client, "plan", input)
		if deleteErr != nil {
			diagnostics.AddError("Could not preview deletion before replacing the switchctl VLAN", deleteErr.Error())
			return
		}
		if deletion.Before != nil {
			return
		}
	}
	diagnostics.AddError("Could not preview switchctl VLAN creation", err.Error())
}

func (r *vlanResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.apply(ctx, req.Config, "create", &resp.State, &resp.Diagnostics)
}

func (r *vlanResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, planPriorVLANID, nil)...)
	r.apply(ctx, req.Config, "update", &resp.State, &resp.Diagnostics)
}

func (r *vlanResource) apply(ctx context.Context, config tfsdk.Config, action string, state *tfsdk.State, diagnostics *diag.Diagnostics) {
	var desired vlanModel
	diagnostics.Append(config.Get(ctx, &desired)...)
	c := configured(r.client, diagnostics)
	if diagnostics.HasError() {
		return
	}
	if desired.hasUnknown() {
		diagnostics.AddError("Unknown switchctl VLAN values", "Resolve all configured VLAN values before applying.")
		return
	}
	if !desired.validateID(diagnostics) {
		return
	}
	input := vlanMutation(action, desired.intent(ctx, action, diagnostics))
	if diagnostics.HasError() {
		return
	}
	result, err := mutate[vlanRow](ctx, c, "apply", input)
	if err != nil {
		diagnostics.AddError("Could not apply switchctl VLAN", err.Error())
		return
	}
	diagnostics.Append(state.Set(ctx, vlanState(*result.After))...)
}

func (r *vlanResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var model vlanModel
	resp.Diagnostics.Append(req.State.Get(ctx, &model)...)
	c := configured(r.client, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	input := vlanMutation("delete", vlanFields{VID: model.VID.ValueInt64()})
	if _, err := mutate[vlanRow](ctx, c, "apply", input); err != nil {
		resp.Diagnostics.AddError("Could not delete switchctl VLAN", err.Error())
	}
}

func (*vlanResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil || !validVID(id) {
		resp.Diagnostics.AddError("Invalid switchctl VLAN import ID", "Use a decimal VLAN ID from 1 to 4094.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vlan_id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), strconv.FormatInt(id, 10))...)
}

func (m vlanModel) hasUnknown() bool {
	return hasUnknown(m.VID, m.Name, m.Tagged, m.Untagged)
}

func (m vlanModel) validateID(diagnostics *diag.Diagnostics) bool {
	if validVID(m.VID.ValueInt64()) {
		return true
	}
	diagnostics.AddAttributeError(path.Root("vlan_id"), "Invalid VLAN ID", "Specify a VLAN ID from 1 to 4094.")
	return false
}

func (m vlanModel) intent(ctx context.Context, action string, diagnostics *diag.Diagnostics) vlanFields {
	if action == "create" && m.Name.ValueString() == "" {
		diagnostics.AddAttributeError(path.Root("name"), "Missing VLAN name", "A non-empty name is required when creating a VLAN.")
	} else if !m.Name.IsNull() && m.Name.ValueString() == "" {
		diagnostics.AddAttributeError(path.Root("name"), "Empty VLAN name", "Specify a non-empty name or omit it to preserve the current name.")
	}
	return vlanFields{
		VID:      m.VID.ValueInt64(),
		Name:     m.Name.ValueStringPointer(),
		Tagged:   portsIntent(ctx, m.Tagged, "tagged_ports", diagnostics),
		Untagged: portsIntent(ctx, m.Untagged, "untagged_ports", diagnostics),
	}
}

func portsIntent(ctx context.Context, field types.Set, name string, diagnostics *diag.Diagnostics) *[]string {
	if field.IsNull() {
		return nil
	}
	ports := make([]string, 0, len(field.Elements()))
	diagnostics.Append(field.ElementsAs(ctx, &ports, false)...)
	if !validPortList(ports) {
		diagnostics.AddAttributeError(path.Root(name), "Invalid switchctl port set", "Port identifiers must be non-empty strings.")
	}
	return &ports
}

func vlanState(row vlanRow) vlanModel {
	return vlanModel{
		ID:  types.StringValue(strconv.FormatInt(row.VID, 10)),
		VID: types.Int64Value(row.VID), Name: types.StringPointerValue(row.Name),
		Tagged: portSet(row.Tagged), Untagged: portSet(row.Untagged),
	}
}
