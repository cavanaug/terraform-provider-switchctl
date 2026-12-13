// Package switchctlprovider adapts the switchctl CLI's v1 contract to Terraform.
package switchctlprovider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type Provider struct{}

func New() provider.Provider { return &Provider{} }

func (*Provider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "switchctl"
}

func (*Provider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Manage supported switches through the switchctl v1 JSON API.", Attributes: map[string]schema.Attribute{
		"host":       schema.StringAttribute{Optional: true, Description: "Switch address or origin. Defaults to SWITCHCTL_HOST."},
		"username":   schema.StringAttribute{Optional: true, Description: "Switch username. Defaults to SWITCHCTL_USERNAME when set. Required for drivers that authenticate with a username."},
		"allow_http": schema.BoolAttribute{Optional: true, Description: "Allow plaintext HTTP. Defaults to false."},
		"cli_path":   schema.StringAttribute{Optional: true, Description: "Absolute path to the switchctl executable. Defaults to switchctl on PATH."},
	}}
}

func (*Provider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg struct {
		Host      types.String `tfsdk:"host"`
		Username  types.String `tfsdk:"username"`
		AllowHTTP types.Bool   `tfsdk:"allow_http"`
		CLIPath   types.String `tfsdk:"cli_path"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if hasUnknown(cfg.Host, cfg.Username, cfg.AllowHTTP, cfg.CLIPath) {
		resp.Diagnostics.AddError("Unknown switchctl configuration", "The switch connection and executable must be known at plan time.")
		return
	}
	host := valueOrEnv(cfg.Host, "SWITCHCTL_HOST")
	if strings.TrimSpace(host) == "" {
		resp.Diagnostics.AddAttributeError(path.Root("host"), "Missing switchctl host", "Set host or SWITCHCTL_HOST.")
		return
	}
	if strings.Contains(host, "@") {
		resp.Diagnostics.AddAttributeError(path.Root("host"), "Invalid switchctl host", "Use an address or origin without embedded credentials. Set SWITCHCTL_PASSWORD in the environment.")
		return
	}
	executable := "switchctl"
	if !cfg.CLIPath.IsNull() {
		executable = cfg.CLIPath.ValueString()
		if !filepath.IsAbs(executable) {
			resp.Diagnostics.AddAttributeError(path.Root("cli_path"), "Invalid switchctl executable path", "Set an absolute path or omit cli_path to use switchctl on PATH.")
			return
		}
	}
	c := &client{
		executable: executable,
		host:       host,
		username:   valueOrEnv(cfg.Username, "SWITCHCTL_USERNAME"),
		allowHTTP:  cfg.AllowHTTP.ValueBool(),
	}
	resp.ResourceData, resp.DataSourceData = c, c
}

func (*Provider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		func() resource.Resource { return &vlanResource{} },
		func() resource.Resource { return &interfaceResource{} },
	}
}

func (*Provider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		func() datasource.DataSource { return &inventory{kind: "device"} },
		func() datasource.DataSource { return &inventory{kind: "vlans"} },
		func() datasource.DataSource { return &inventory{kind: "interfaces"} },
		func() datasource.DataSource { return &inventory{kind: "lags"} },
	}
}

func valueOrEnv(value types.String, key string) string {
	if value.IsNull() {
		return os.Getenv(key)
	}
	return value.ValueString()
}

func hasUnknown(values ...attr.Value) bool {
	for _, value := range values {
		if value.IsUnknown() {
			return true
		}
		if set, ok := value.(types.Set); ok && hasUnknown(set.Elements()...) {
			return true
		}
	}
	return false
}

func configured(data any, diagnostics *diag.Diagnostics) *client {
	if c, ok := data.(*client); ok && c != nil {
		return c
	}
	diagnostics.AddError("switchctl provider not configured", "Configure the provider with a switch host and switchctl executable.")
	return nil
}

func previewDiagnostic(summary string, err error, diagnostics *diag.Diagnostics) {
	if err == nil {
		return
	}
	var failure *apiError
	if errors.As(err, &failure) && (failure.code == "conflict" || failure.code == "not_found") {
		// An earlier Terraform action can change the live VLANs or PVIDs
		// before this resource applies. Apply rechecks every native guard.
		diagnostics.AddWarning(summary, err.Error()+" This preview uses current live state; the operation will be checked again at apply.")
		return
	}
	diagnostics.AddError(summary, err.Error())
}

func portSet(ports []string) types.Set {
	values := make([]attr.Value, 0, len(ports))
	for _, port := range ports {
		values = append(values, types.StringValue(port))
	}
	return types.SetValueMust(types.StringType, values)
}
