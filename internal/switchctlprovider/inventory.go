package switchctlprovider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type inventory struct {
	kind   string
	client *client
}

func (d *inventory) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.kind
}

func (d *inventory) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	var fields map[string]schema.Attribute
	switch d.kind {
	case "device":
		resp.Schema = schema.Schema{Description: "Read the switch identity.", Attributes: map[string]schema.Attribute{
			"brand":    schema.StringAttribute{Computed: true},
			"model":    schema.StringAttribute{Computed: true},
			"hardware": schema.StringAttribute{Computed: true},
			"firmware": schema.StringAttribute{Computed: true},
			"boot":     schema.StringAttribute{Computed: true},
		}}
		return
	case "vlans":
		fields = map[string]schema.Attribute{
			"vlan_id":        schema.Int64Attribute{Computed: true},
			"name":           schema.StringAttribute{Computed: true},
			"tagged_ports":   schema.SetAttribute{Computed: true, ElementType: types.StringType},
			"untagged_ports": schema.SetAttribute{Computed: true, ElementType: types.StringType},
		}
	case "interfaces":
		fields = map[string]schema.Attribute{
			"port":        schema.StringAttribute{Computed: true},
			"pvid":        schema.Int64Attribute{Computed: true},
			"description": schema.StringAttribute{Computed: true},
			"enabled":     schema.BoolAttribute{Computed: true},
			"link_up":     schema.BoolAttribute{Computed: true},
			"admission":   schema.StringAttribute{Computed: true},
		}
	case "lags":
		fields = map[string]schema.Attribute{
			"lag_id":  schema.StringAttribute{Computed: true},
			"members": schema.SetAttribute{Computed: true, ElementType: types.StringType},
			"mode":    schema.StringAttribute{Computed: true},
		}
	}
	resp.Schema = schema.Schema{Description: "Read the switch's " + d.kind + ".", Attributes: map[string]schema.Attribute{
		d.kind: schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: fields}},
	}}
}

func (d *inventory) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData != nil {
		d.client = configured(req.ProviderData, &resp.Diagnostics)
	}
}

func (d *inventory) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	c := configured(d.client, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	var err error
	switch d.kind {
	case "device":
		err = d.readDevice(ctx, c, resp)
	case "vlans":
		err = setInventory(ctx, c, d.kind, resp, func(row vlanRow) vlanInventory {
			return vlanInventory{
				VID: row.VID, Name: types.StringPointerValue(row.Name),
				Tagged: portSet(row.Tagged), Untagged: portSet(row.Untagged),
			}
		})
	case "interfaces":
		err = setInventory(ctx, c, d.kind, resp, func(row interfaceRow) interfaceInventory {
			m := interfaceState(row)
			return interfaceInventory{
				Port: m.Port, PVID: m.PVID, Description: m.Description, Enabled: m.Enabled,
				LinkUp: types.BoolPointerValue(row.LinkUp), Admission: m.Admission,
			}
		})
	case "lags":
		err = setInventory(ctx, c, d.kind, resp, func(row lagRow) lagInventory {
			return lagInventory{ID: row.ID, Members: portSet(row.Members), Mode: types.StringPointerValue(row.Mode)}
		})
	}
	if err != nil {
		resp.Diagnostics.AddError("Could not read switchctl "+d.kind, err.Error())
	}
}

func (d *inventory) readDevice(ctx context.Context, c *client, resp *datasource.ReadResponse) error {
	var row deviceRow
	if err := c.call(ctx, d.kind, nil, &row); err != nil {
		return err
	}
	if row.Brand == nil || row.Model == nil || row.Firmware == nil {
		return invalidResponse(d.kind)
	}
	state := deviceInventory{
		Brand: types.StringPointerValue(row.Brand), Model: types.StringPointerValue(row.Model), Hardware: types.StringPointerValue(row.Hardware),
		Firmware: types.StringPointerValue(row.Firmware), Boot: types.StringPointerValue(row.Boot),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	return nil
}

func setInventory[T interface{ valid() bool }, State any](ctx context.Context, c *client, kind string, resp *datasource.ReadResponse, toState func(T) State) error {
	rows, err := inventoryRows[T](ctx, c, kind)
	if err != nil {
		return err
	}
	state := make([]State, 0, len(rows))
	for _, row := range rows {
		state = append(state, toState(row))
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(kind), state)...)
	return nil
}

type deviceInventory struct {
	Brand    types.String `tfsdk:"brand"`
	Model    types.String `tfsdk:"model"`
	Hardware types.String `tfsdk:"hardware"`
	Firmware types.String `tfsdk:"firmware"`
	Boot     types.String `tfsdk:"boot"`
}

type vlanInventory struct {
	VID      int64        `tfsdk:"vlan_id"`
	Name     types.String `tfsdk:"name"`
	Tagged   types.Set    `tfsdk:"tagged_ports"`
	Untagged types.Set    `tfsdk:"untagged_ports"`
}

type interfaceInventory struct {
	Port        types.String `tfsdk:"port"`
	PVID        types.Int64  `tfsdk:"pvid"`
	Description types.String `tfsdk:"description"`
	Enabled     types.Bool   `tfsdk:"enabled"`
	LinkUp      types.Bool   `tfsdk:"link_up"`
	Admission   types.String `tfsdk:"admission"`
}

type lagInventory struct {
	ID      string       `tfsdk:"lag_id"`
	Members types.Set    `tfsdk:"members"`
	Mode    types.String `tfsdk:"mode"`
}
