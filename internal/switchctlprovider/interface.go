package switchctlprovider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type interfaceResource struct{ client *client }

type interfaceModel struct {
	ID          types.String `tfsdk:"id"`
	Port        types.String `tfsdk:"port"`
	PVID        types.Int64  `tfsdk:"pvid"`
	Description types.String `tfsdk:"description"`
	Enabled     types.Bool   `tfsdk:"enabled"`
	Admission   types.String `tfsdk:"admission"`
}

func (*interfaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_interface"
}

func (*interfaceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Adopt an existing interface and manage supported settings. Destroy forgets it without resetting the switch.", Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true},
		"port": schema.StringAttribute{Required: true, Description: "Opaque port ID, as reported by switchctl_interfaces.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		"pvid":        schema.Int64Attribute{Optional: true, Computed: true, Description: "Ingress VLAN ID, where supported."},
		"description": schema.StringAttribute{Optional: true, Computed: true, Description: "Port description. An empty string clears it, where supported."},
		"enabled":     schema.BoolAttribute{Optional: true, Computed: true, Description: "Administrative state, where supported."},
		"admission":   schema.StringAttribute{Optional: true, Computed: true, Description: "Ingress admission mode, where supported."},
	}}
}

func (r *interfaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData != nil {
		r.client = configured(req.ProviderData, &resp.Diagnostics)
	}
}

func (r *interfaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var model interfaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &model)...)
	c := configured(r.client, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := findInterface(ctx, c, model.Port.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Could not read switchctl interface", err.Error())
		return
	}
	if row == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, interfaceState(*row))...)
}

func findInterface(ctx context.Context, c *client, id string) (*interfaceRow, error) {
	rows, err := inventoryRows[interfaceRow](ctx, c, "interfaces")
	if err != nil {
		return nil, err
	}
	var found *interfaceRow
	for _, row := range rows {
		if row.Port == id {
			if found != nil {
				return nil, invalidResponse("interfaces")
			}
			found = &row
		}
	}
	return found, nil
}

func (r *interfaceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.client == nil || req.Plan.Raw.IsNull() || req.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	var desired interfaceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &desired)...)
	if resp.Diagnostics.HasError() || desired.hasUnknown() {
		return
	}
	fields := desired.intent(&resp.Diagnostics)
	if !resp.Diagnostics.HasError() && fields.hasSettings() {
		_, err := mutate[interfaceRow](ctx, r.client, "plan", interfaceMutation(fields))
		previewDiagnostic("Could not preview switchctl interface change", err, &resp.Diagnostics)
	}
}

func (r *interfaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.apply(ctx, req.Config, &resp.State, &resp.Diagnostics)
}

func (r *interfaceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	r.apply(ctx, req.Config, &resp.State, &resp.Diagnostics)
}

func (r *interfaceResource) apply(ctx context.Context, config tfsdk.Config, state *tfsdk.State, diagnostics *diag.Diagnostics) {
	var desired interfaceModel
	diagnostics.Append(config.Get(ctx, &desired)...)
	c := configured(r.client, diagnostics)
	if diagnostics.HasError() {
		return
	}
	if desired.hasUnknown() {
		diagnostics.AddError("Unknown switchctl interface values", "Resolve all configured port values before applying.")
		return
	}
	fields := desired.intent(diagnostics)
	if diagnostics.HasError() {
		return
	}
	if !fields.hasSettings() {
		row, err := findInterface(ctx, c, fields.Port)
		if err == nil && row == nil {
			err = contractError("not_found")
		}
		if err != nil {
			diagnostics.AddError("Could not adopt switchctl interface", err.Error())
			return
		}
		diagnostics.Append(state.Set(ctx, interfaceState(*row))...)
		return
	}
	result, err := mutate[interfaceRow](ctx, c, "apply", interfaceMutation(fields))
	if err != nil {
		diagnostics.AddError("Could not apply switchctl interface", err.Error())
		return
	}
	diagnostics.Append(state.Set(ctx, interfaceState(*result.After))...)
}

// Terraform removes the resource from state. Fixed hardware is left alone.
func (*interfaceResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

func (*interfaceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID == "" {
		resp.Diagnostics.AddError("Invalid switchctl interface import ID", "Use the port ID reported by switchctl_interfaces.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("port"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

func (m interfaceModel) hasUnknown() bool {
	return hasUnknown(m.Port, m.PVID, m.Description, m.Enabled, m.Admission)
}

func (m interfaceModel) intent(diagnostics *diag.Diagnostics) interfaceFields {
	if m.Port.ValueString() == "" {
		diagnostics.AddAttributeError(path.Root("port"), "Missing switchctl port ID", "Specify a non-empty port identifier from switchctl_interfaces.")
	}
	if !m.PVID.IsNull() && !validVID(m.PVID.ValueInt64()) {
		diagnostics.AddAttributeError(path.Root("pvid"), "Invalid PVID", "Specify a VLAN ID from 1 to 4094.")
	}
	return interfaceFields{
		Port: m.Port.ValueString(), PVID: m.PVID.ValueInt64Pointer(), Description: m.Description.ValueStringPointer(),
		Enabled: m.Enabled.ValueBoolPointer(), Admission: m.Admission.ValueStringPointer(),
	}
}

func (f interfaceFields) hasSettings() bool {
	return f.PVID != nil || f.Description != nil || f.Enabled != nil || f.Admission != nil
}

func interfaceState(row interfaceRow) interfaceModel {
	return interfaceModel{
		ID: types.StringValue(row.Port), Port: types.StringValue(row.Port),
		PVID: types.Int64PointerValue(row.PVID), Description: types.StringPointerValue(row.Description),
		Enabled: types.BoolPointerValue(row.Enabled), Admission: types.StringPointerValue(row.Admission),
	}
}
