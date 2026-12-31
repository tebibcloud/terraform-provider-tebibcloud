package provider

import (
	"context"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// keepUnless is UseStateForUnknown, except when one of the named attributes changes in the
// plan: then the value is left unknown, because the change can move it (a resize changes
// a VM's vCPUs; starting a stopped VM gives it addresses).
//
// A value that is not filled in yet (null or "", such as an address before the resource has
// started) is left unknown too: the platform can fill it in while the update waits.
//
// With whenActive the prior value, also an empty one, is kept only if the resource was active.
// While it is scheduled, creating or updating, its state and what is observed of it still move,
// and Terraform fails an apply that returns another value than the plan showed.
type keepUnless struct {
	watch      []string
	whenActive bool
}

func (m keepUnless) Description(context.Context) string {
	desc := "Keeps the prior value once it is set"
	if m.whenActive {
		desc = "Keeps the prior value once the resource is active"
	}
	if len(m.watch) > 0 {
		desc += ", unless " + strings.Join(m.watch, " or ") + " changes"
	}
	return desc + "."
}

func (m keepUnless) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m keepUnless) keep(ctx context.Context, state tfsdk.State, plan tfsdk.Plan, prior attr.Value, planned attr.Value) bool {
	if prior == nil || !planned.IsUnknown() || plan.Raw.IsNull() || state.Raw.IsNull() {
		return false
	}
	if m.whenActive {
		var life types.String
		if d := state.GetAttribute(ctx, path.Root("state"), &life); d.HasError() || !isActive(life) {
			return false
		}
	} else if prior.IsNull() || prior.Equal(types.StringValue("")) {
		return false
	}
	for _, name := range m.watch {
		var before, after attr.Value
		if d := state.GetAttribute(ctx, path.Root(name), &before); d.HasError() {
			return false
		}
		if d := plan.GetAttribute(ctx, path.Root(name), &after); d.HasError() {
			return false
		}
		if after.IsUnknown() || !before.Equal(after) {
			return false
		}
	}
	return true
}

type keepStringUnless struct{ keepUnless }

func (m keepStringUnless) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if m.keep(ctx, req.State, req.Plan, req.StateValue, req.PlanValue) {
		resp.PlanValue = req.StateValue
	}
}

type keepInt64Unless struct{ keepUnless }

func (m keepInt64Unless) PlanModifyInt64(ctx context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if m.keep(ctx, req.State, req.Plan, req.StateValue, req.PlanValue) {
		resp.PlanValue = req.StateValue
	}
}

type keepBoolUnless struct{ keepUnless }

func (m keepBoolUnless) PlanModifyBool(ctx context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if m.keep(ctx, req.State, req.Plan, req.StateValue, req.PlanValue) {
		resp.PlanValue = req.StateValue
	}
}

// isActive is true for a resource that has started and has no change in progress.
func isActive(state types.String) bool { return state.ValueString() == "active" }

func stringKeepUnless(watch ...string) planmodifier.String {
	return keepStringUnless{keepUnless{watch: watch}}
}

func stringKeepWhenActive(watch ...string) planmodifier.String {
	return keepStringUnless{keepUnless{watch: watch, whenActive: true}}
}

func int64KeepUnless(watch ...string) planmodifier.Int64 {
	return keepInt64Unless{keepUnless{watch: watch}}
}

func boolKeepWhenActive(watch ...string) planmodifier.Bool {
	return keepBoolUnless{keepUnless{watch: watch, whenActive: true}}
}

// replaceIfShrinks replaces a resource when a size goes down (sizes only grow in place).
func replaceIfShrinks() planmodifier.Int64 {
	return int64planmodifier.RequiresReplaceIf(
		func(ctx context.Context, req planmodifier.Int64Request, resp *int64planmodifier.RequiresReplaceIfFuncResponse) {
			if req.StateValue.IsNull() || req.PlanValue.IsUnknown() || req.PlanValue.IsNull() {
				return
			}
			resp.RequiresReplace = req.PlanValue.ValueInt64() < req.StateValue.ValueInt64()
		},
		"Disks only grow in place: a smaller size replaces the resource (its data is lost).",
		"Disks only grow in place: a smaller size replaces the resource (its data is lost).",
	)
}
