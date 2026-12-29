package generic

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	frameworkprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	providerschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/volcengine/terraform-provider-volcenginecc/internal/base"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
)

func vpcEndpointTestSchema() schema.Schema {
	return schema.Schema{Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"description": schema.StringAttribute{
			Optional:      true,
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"ip_address_versions": schema.SetAttribute{
			ElementType:   types.StringType,
			Optional:      true,
			Computed:      true,
			PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
		},
		"security_group_ids": schema.SetAttribute{
			ElementType:   types.StringType,
			Optional:      true,
			Computed:      true,
			PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
		},
		"tags": schema.SetNestedAttribute{
			Optional:      true,
			Computed:      true,
			PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"key": schema.StringAttribute{
					Optional:      true,
					Computed:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
				},
				"value": schema.StringAttribute{
					Optional:      true,
					Computed:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
				},
			}},
		},
		"zones": schema.SetNestedAttribute{
			Optional:      true,
			Computed:      true,
			PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"private_ip_address": schema.StringAttribute{
					Optional:      true,
					Computed:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
				},
				"private_ipv_6_address": schema.StringAttribute{
					Optional:      true,
					Computed:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
				},
				"subnet_id": schema.StringAttribute{
					Optional:      true,
					Computed:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
				},
				"zone_id": schema.StringAttribute{
					Optional:      true,
					Computed:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
				},
			}},
		},
	}}
}

type vpcEndpointPlanTestProvider struct {
	ccClient *cloudcontrol.CloudControl
}

func (vpcEndpointPlanTestProvider) Metadata(_ context.Context, _ frameworkprovider.MetadataRequest, response *frameworkprovider.MetadataResponse) {
	response.TypeName = "test"
}

func (vpcEndpointPlanTestProvider) Schema(_ context.Context, _ frameworkprovider.SchemaRequest, response *frameworkprovider.SchemaResponse) {
	response.Schema = providerschema.Schema{}
}

func (p vpcEndpointPlanTestProvider) Configure(_ context.Context, _ frameworkprovider.ConfigureRequest, response *frameworkprovider.ConfigureResponse) {
	if p.ccClient != nil {
		response.ResourceData = updateTestProvider{client: p.ccClient}
	}
}

func (vpcEndpointPlanTestProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

func (vpcEndpointPlanTestProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{vpcEndpointPlanTestResource}
}

func vpcEndpointPlanTestResource() resource.Resource {
	value, err := NewResource(context.Background(),
		resourceWithCloudControlTypeName(volcenginePrivateLinkVpcEndpointType),
		resourceWithTerraformTypeName("test_privatelink_vpc_endpoint"),
		resourceWithTerraformSchema(vpcEndpointTestSchema()),
		resourceWithAttributeNameMap(map[string]string{
			"id":                    "ID",
			"description":           "Description",
			"ip_address_versions":   "IpAddressVersions",
			"security_group_ids":    "SecurityGroupIds",
			"tags":                  "Tags",
			"key":                   "Key",
			"value":                 "Value",
			"zones":                 "Zones",
			"private_ip_address":    "PrivateIpAddress",
			"private_ipv_6_address": "PrivateIpv6Address",
			"subnet_id":             "SubnetId",
			"zone_id":               "ZoneId",
		}),
	)
	if err != nil {
		panic(err)
	}
	return value
}

func vpcEndpointTestTypes() (tftypes.Object, tftypes.Set, tftypes.Object) {
	zoneObj := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"private_ip_address":    tftypes.String,
		"private_ipv_6_address": tftypes.String,
		"subnet_id":             tftypes.String,
		"zone_id":               tftypes.String,
	}}
	zoneSet := tftypes.Set{ElementType: zoneObj}
	tagObj := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"key":   tftypes.String,
		"value": tftypes.String,
	}}
	resObj := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"id":                  tftypes.String,
		"description":         tftypes.String,
		"ip_address_versions": tftypes.Set{ElementType: tftypes.String},
		"security_group_ids":  tftypes.Set{ElementType: tftypes.String},
		"tags":                tftypes.Set{ElementType: tagObj},
		"zones":               zoneSet,
	}}
	return resObj, zoneSet, zoneObj
}

func vpcEndpointZoneVal(zoneObj tftypes.Object, zoneID, subnetID, ipv4, ipv6 any) tftypes.Value {
	return tftypes.NewValue(zoneObj, map[string]tftypes.Value{
		"zone_id":               tftypes.NewValue(tftypes.String, zoneID),
		"subnet_id":             tftypes.NewValue(tftypes.String, subnetID),
		"private_ip_address":    tftypes.NewValue(tftypes.String, ipv4),
		"private_ipv_6_address": tftypes.NewValue(tftypes.String, ipv6),
	})
}

func vpcEndpointResVal(resObj tftypes.Object, zoneSet tftypes.Set, id, desc any, ipVersions, sgIDs []string, tags [][2]string, zones []tftypes.Value) tftypes.Value {
	var ipVal tftypes.Value
	if ipVersions == nil {
		ipVal = tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, nil)
	} else {
		elems := make([]tftypes.Value, len(ipVersions))
		for i, v := range ipVersions {
			elems[i] = tftypes.NewValue(tftypes.String, v)
		}
		ipVal = tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, elems)
	}
	var sgVal tftypes.Value
	if sgIDs == nil {
		sgVal = tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, nil)
	} else {
		elems := make([]tftypes.Value, len(sgIDs))
		for i, v := range sgIDs {
			elems[i] = tftypes.NewValue(tftypes.String, v)
		}
		sgVal = tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, elems)
	}
	tagObj := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"key": tftypes.String, "value": tftypes.String}}
	var tagVal tftypes.Value
	if tags == nil {
		tagVal = tftypes.NewValue(tftypes.Set{ElementType: tagObj}, nil)
	} else {
		elems := make([]tftypes.Value, len(tags))
		for i, kv := range tags {
			elems[i] = tftypes.NewValue(tagObj, map[string]tftypes.Value{
				"key":   tftypes.NewValue(tftypes.String, kv[0]),
				"value": tftypes.NewValue(tftypes.String, kv[1]),
			})
		}
		tagVal = tftypes.NewValue(tftypes.Set{ElementType: tagObj}, elems)
	}
	var zonesVal tftypes.Value
	if zones == nil {
		zonesVal = tftypes.NewValue(zoneSet, nil)
	} else {
		zonesVal = tftypes.NewValue(zoneSet, zones)
	}
	return tftypes.NewValue(resObj, map[string]tftypes.Value{
		"id":                  tftypes.NewValue(tftypes.String, id),
		"description":         tftypes.NewValue(tftypes.String, desc),
		"ip_address_versions": ipVal,
		"security_group_ids":  sgVal,
		"tags":                tagVal,
		"zones":               zonesVal,
	})
}

func planVpcEndpointChange(t *testing.T, server tfprotov6.ProviderServer, resType tftypes.Type, config, prior, proposed tftypes.Value) tftypes.Value {
	t.Helper()
	resp, err := server.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "test_privatelink_vpc_endpoint",
		Config:           identityPlanDynamicValue(t, resType, config),
		PriorState:       identityPlanDynamicValue(t, resType, prior),
		ProposedNewState: identityPlanDynamicValue(t, resType, proposed),
	})
	if err != nil {
		t.Fatalf("PlanResourceChange() error = %v", err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("PlanResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
		}
	}
	planned, err := resp.PlannedState.Unmarshal(resType)
	if err != nil {
		t.Fatalf("unmarshalling planned state: %v", err)
	}
	return planned
}

func TestPlanResourceChangeNormalizesVpcEndpointZonesZeroDiff(t *testing.T) {
	t.Parallel()

	resObj, zoneSet, zoneObj := vpcEndpointTestTypes()
	server := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{})()

	cases := map[string]struct {
		configZones   []tftypes.Value
		priorZones    []tftypes.Value
		proposedZones []tftypes.Value
	}{
		"shanghai 3-zone reordered with broken Upjet cross-wired IPs": {
			configZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
			},
			priorZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
			},
			// Simulate pre-fix Upjet swapping a<->c IPs in ProposedNewState.
			proposedZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.44.254", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.1.148", nil),
			},
		},
		"beijing 3-zone permutation [a,c,d] vs [c,d,a]": {
			configZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-beijing-a", "subnet-a", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-c", "subnet-c", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-d", "subnet-d", nil, nil),
			},
			priorZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-beijing-c", "subnet-c", "10.0.33.205", nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-d", "subnet-d", "10.0.48.15", nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-a", "subnet-a", "10.0.3.216", nil),
			},
			proposedZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-beijing-a", "subnet-a", "10.0.33.205", nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-c", "subnet-c", "10.0.48.15", nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-d", "subnet-d", "10.0.3.216", nil),
			},
		},
		"beijing 3-zone permutation [a,c,d] vs [d,a,c]": {
			configZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-beijing-a", "subnet-a", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-c", "subnet-c", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-d", "subnet-d", nil, nil),
			},
			priorZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-beijing-d", "subnet-d", "10.0.48.30", nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-a", "subnet-a", "10.0.4.45", nil),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-c", "subnet-c", "10.0.34.136", nil),
			},
			proposedZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-beijing-a", "subnet-a", tftypes.UnknownValue, tftypes.UnknownValue),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-c", "subnet-c", tftypes.UnknownValue, tftypes.UnknownValue),
				vpcEndpointZoneVal(zoneObj, "cn-beijing-d", "subnet-d", tftypes.UnknownValue, tftypes.UnknownValue),
			},
		},
		"single-az apiserver endpoint": {
			configZones:   []tftypes.Value{vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil)},
			priorZones:    []tftypes.Value{vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.172", nil)},
			proposedZones: []tftypes.Value{vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.172", nil)},
		},
		"subnet-only imported endpoint degrades safely to prior": {
			configZones:   []tftypes.Value{vpcEndpointZoneVal(zoneObj, nil, "subnet-a", nil, nil)},
			priorZones:    []tftypes.Value{vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil)},
			proposedZones: []tftypes.Value{vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil)},
		},
		"omitted zones keeps prior": {
			configZones: nil,
			priorZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
			},
			proposedZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, [][2]string{{"k", "v"}}, tc.configZones)
			prior := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, [][2]string{{"k", "v"}}, tc.priorZones)
			prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, [][2]string{{"k", "v"}}, tc.proposedZones)

			planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
			if paths := filteredPlanDiffPaths(t, planned, prior); len(paths) != 0 {
				t.Fatalf("filtered diff paths = %v, want none\nplanned = %s", paths, planned)
			}
		})
	}
}

func TestPlanResourceChangeVpcEndpointZoneMutations(t *testing.T) {
	t.Parallel()

	resObj, zoneSet, zoneObj := vpcEndpointTestTypes()
	server := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{})()

	priorZones := []tftypes.Value{
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
	}
	prior := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, priorZones)

	t.Run("insert fourth zone first middle last without inheriting prior IPs", func(t *testing.T) {
		positions := map[string][]tftypes.Value{
			"first": {
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-d", "subnet-d", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
			},
			"middle": {
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-d", "subnet-d", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
			},
			"last": {
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-d", "subnet-d", nil, nil),
			},
		}
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-d", "subnet-d", tftypes.UnknownValue, tftypes.UnknownValue),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		})
		for pos, cfgZones := range positions {
			t.Run(pos, func(t *testing.T) {
				cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
				prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
				planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
				gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
				if !gotZones.Equal(want) {
					t.Fatalf("planned zones =\n  %s\nwant:\n  %s", gotZones, want)
				}
			})
		}
	})

	t.Run("remove existing zone preserves surviving zone IPs", func(t *testing.T) {
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
		}
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("planned zones =\n  %s\nwant:\n  %s", gotZones, want)
		}
	})

	t.Run("replace subnet in existing zone does not inherit old subnet IP", func(t *testing.T) {
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a-new", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
		}
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a-new", tftypes.UnknownValue, tftypes.UnknownValue),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("planned zones =\n  %s\nwant:\n  %s", gotZones, want)
		}
	})

	t.Run("explicit IPv4 and IPv6 edits are retained", func(t *testing.T) {
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.200", "fd00::1"),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
		}
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4", "ipv6"}, []string{"sg-1"}, nil, cfgZones)
		prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4", "ipv6"}, []string{"sg-1"}, nil, cfgZones)
		planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.200", "fd00::1"),
			// IPv6 newly enabled -> omitted IPv6 becomes unknown for allocation while IPv4 is preserved.
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", tftypes.UnknownValue),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", tftypes.UnknownValue),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("planned zones =\n  %s\nwant:\n  %s", gotZones, want)
		}
	})

	t.Run("unknown ip_address_versions keeps omitted IPv6 unknown for existing IPv4 endpoint", func(t *testing.T) {
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
		}
		unknownSet := tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, tftypes.UnknownValue)
		unknownElemSet := tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, []tftypes.Value{
			tftypes.NewValue(tftypes.String, "ipv4"),
			tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
		})
		for name, ipVersionsVal := range map[string]tftypes.Value{
			"unknown set":     unknownSet,
			"unknown element": unknownElemSet,
		} {
			t.Run(name, func(t *testing.T) {
				cfg := tftypes.NewValue(resObj, map[string]tftypes.Value{
					"id":                  tftypes.NewValue(tftypes.String, nil),
					"description":         tftypes.NewValue(tftypes.String, "ep"),
					"ip_address_versions": ipVersionsVal,
					"security_group_ids":  tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, []tftypes.Value{tftypes.NewValue(tftypes.String, "sg-1")}),
					"tags":                tftypes.NewValue(resObj.AttributeTypes["tags"], nil),
					"zones":               tftypes.NewValue(zoneSet, cfgZones),
				})
				prop := tftypes.NewValue(resObj, map[string]tftypes.Value{
					"id":                  tftypes.NewValue(tftypes.String, "ep-1"),
					"description":         tftypes.NewValue(tftypes.String, "ep"),
					"ip_address_versions": ipVersionsVal,
					"security_group_ids":  tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, []tftypes.Value{tftypes.NewValue(tftypes.String, "sg-1")}),
					"tags":                tftypes.NewValue(resObj.AttributeTypes["tags"], nil),
					"zones":               tftypes.NewValue(zoneSet, cfgZones),
				})
				planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
				gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
				want := tftypes.NewValue(zoneSet, []tftypes.Value{
					vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", tftypes.UnknownValue),
					vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", tftypes.UnknownValue),
					vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", tftypes.UnknownValue),
				})
				if !gotZones.Equal(want) {
					t.Fatalf("planned zones =\n  %s\nwant:\n  %s", gotZones, want)
				}
			})
		}
	})

	t.Run("unknown identity keeps omitted IPs unknown on all elements for monotonic refinement", func(t *testing.T) {
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, tftypes.UnknownValue, "subnet-x", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
		}
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		planned := planVpcEndpointChange(t, server, resObj, cfg, prior, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, tftypes.UnknownValue, "subnet-x", tftypes.UnknownValue, tftypes.UnknownValue),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", tftypes.UnknownValue, tftypes.UnknownValue),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("planned zones =\n  %s\nwant:\n  %s", gotZones, want)
		}
	})

	t.Run("duplicate prior key skips inheritance for that key while duplicate config degrades safely", func(t *testing.T) {
		dupPrior := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.10", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.11", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
		})
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
		}
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		planned := planVpcEndpointChange(t, server, resObj, cfg, dupPrior, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", tftypes.UnknownValue, tftypes.UnknownValue),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("duplicate prior planned zones =\n  %s\nwant:\n  %s", gotZones, want)
		}

		dupCfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.50", nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
		}
		dupCfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, dupCfgZones)
		dupProp := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, dupCfgZones)
		// Safe degradation: duplicate config keys return the Framework plan without error.
		plannedDupCfg := planVpcEndpointChange(t, server, resObj, dupCfg, prior, dupProp)
		if plannedDupCfg.IsNull() || !plannedDupCfg.IsKnown() {
			t.Fatalf("duplicate config degraded plan unexpectedly invalid: %s", plannedDupCfg)
		}
	})

	t.Run("create with null prior keeps omitted IPs unknown", func(t *testing.T) {
		cfgZones := []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
		}
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		nullPrior := tftypes.NewValue(resObj, nil)
		prop := vpcEndpointResVal(resObj, zoneSet, tftypes.UnknownValue, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
		planned := planVpcEndpointChange(t, server, resObj, cfg, nullPrior, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", tftypes.UnknownValue, tftypes.UnknownValue),
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", tftypes.UnknownValue, tftypes.UnknownValue),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("create planned zones =\n  %s\nwant:\n  %s", gotZones, want)
		}
	})

	t.Run("omitted zones while enabling IPv6 marks empty prior IPv6 unknown", func(t *testing.T) {
		priorEmptyIPv6 := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", ""),
		})
		cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4", "ipv6"}, []string{"sg-1"}, nil, nil)
		prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4", "ipv6"}, []string{"sg-1"}, nil, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", ""),
		})
		planned := planVpcEndpointChange(t, server, resObj, cfg, priorEmptyIPv6, prop)
		gotZones, _ := privateLinkObjectAttr(planned, plVpcEndpointZonesAttr)
		want := tftypes.NewValue(zoneSet, []tftypes.Value{
			vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", tftypes.UnknownValue),
		})
		if !gotZones.Equal(want) {
			t.Fatalf("omitted zones planned =\n  %s\nwant:\n  %s", gotZones, want)
		}
	})
}

func TestUpdateVpcEndpointSuppressesOrderOnlyZonePatches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	resObj, zoneSet, zoneObj := vpcEndpointTestTypes()

	priorZones := []tftypes.Value{
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
	}
	cfgZones := []tftypes.Value{
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
	}

	cases := map[string]struct {
		cfgDesc         string
		cfgSGs          []string
		cfgTags         [][2]string
		cfgZones        []tftypes.Value
		remoteZoneOrder string
		wantPatchPrefix string
		wantZonePatch   bool
	}{
		"description-only change emits no /Zones patch": {
			cfgDesc:         "new-desc",
			cfgSGs:          []string{"sg-1"},
			cfgTags:         [][2]string{{"k", "v"}},
			cfgZones:        cfgZones,
			remoteZoneOrder: `[{"PrivateIpAddress":"10.0.44.254","SubnetId":"subnet-c","ZoneId":"cn-shanghai-c"},{"PrivateIpAddress":"10.0.16.173","SubnetId":"subnet-b","ZoneId":"cn-shanghai-b"},{"PrivateIpAddress":"10.0.1.148","SubnetId":"subnet-a","ZoneId":"cn-shanghai-a"}]`,
			wantPatchPrefix: "/Description",
			wantZonePatch:   false,
		},
		"tags-only change emits no /Zones patch even when live order changes": {
			cfgDesc:         "old-desc",
			cfgSGs:          []string{"sg-1"},
			cfgTags:         [][2]string{{"k", "v2"}},
			cfgZones:        cfgZones,
			remoteZoneOrder: `[{"PrivateIpAddress":"10.0.16.173","SubnetId":"subnet-b","ZoneId":"cn-shanghai-b"},{"PrivateIpAddress":"10.0.1.148","SubnetId":"subnet-a","ZoneId":"cn-shanghai-a"},{"PrivateIpAddress":"10.0.44.254","SubnetId":"subnet-c","ZoneId":"cn-shanghai-c"}]`,
			wantPatchPrefix: "/Tags",
			wantZonePatch:   false,
		},
		"security-group-only change emits no /Zones patch": {
			cfgDesc:         "old-desc",
			cfgSGs:          []string{"sg-2"},
			cfgTags:         [][2]string{{"k", "v"}},
			cfgZones:        cfgZones,
			remoteZoneOrder: `[{"PrivateIpAddress":"10.0.44.254","SubnetId":"subnet-c","ZoneId":"cn-shanghai-c"},{"PrivateIpAddress":"10.0.16.173","SubnetId":"subnet-b","ZoneId":"cn-shanghai-b"},{"PrivateIpAddress":"10.0.1.148","SubnetId":"subnet-a","ZoneId":"cn-shanghai-a"}]`,
			wantPatchPrefix: "/SecurityGroupIds",
			wantZonePatch:   false,
		},
		"explicit IPv4 change is NOT suppressed": {
			cfgDesc: "old-desc",
			cfgSGs:  []string{"sg-1"},
			cfgTags: [][2]string{{"k", "v"}},
			cfgZones: []tftypes.Value{
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.200", nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
				vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
			},
			remoteZoneOrder: `[{"PrivateIpAddress":"10.0.44.254","SubnetId":"subnet-c","ZoneId":"cn-shanghai-c"},{"PrivateIpAddress":"10.0.16.173","SubnetId":"subnet-b","ZoneId":"cn-shanghai-b"},{"PrivateIpAddress":"10.0.1.148","SubnetId":"subnet-a","ZoneId":"cn-shanghai-a"}]`,
			wantPatchPrefix: "/Zones",
			wantZonePatch:   true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var updateCalls int
			var lastPatch []map[string]any
			remoteProps := `{"Description":"old-desc","IpAddressVersions":["ipv4"],"SecurityGroupIds":["sg-1"],"Tags":[{"Key":"k","Value":"v"}],"Zones":` + tc.remoteZoneOrder + `}`

			client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
				var result any
				switch req.URL.Query().Get("Action") {
				case "GetResource":
					result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": remoteProps}}
				case "UpdateResource":
					updateCalls++
					var input cloudcontrol.UpdateResourceInput
					if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
						t.Fatal(err)
					}
					b, _ := json.Marshal(input.PatchDocument)
					_ = json.Unmarshal(b, &lastPatch)
					result = map[string]any{"OperationStatus": base.SUCCESS, "EventTime": time.Now().UTC().Format(time.RFC3339)}
				default:
					t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
			})

			server := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
			dvEmpty, _ := tfprotov6.NewDynamicValue(tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
			if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &dvEmpty}); err != nil {
				t.Fatal(err)
			}

			prior := vpcEndpointResVal(resObj, zoneSet, "ep-1", "old-desc", []string{"ipv4"}, []string{"sg-1"}, [][2]string{{"k", "v"}}, priorZones)
			cfg := vpcEndpointResVal(resObj, zoneSet, nil, tc.cfgDesc, []string{"ipv4"}, tc.cfgSGs, tc.cfgTags, tc.cfgZones)
			prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", tc.cfgDesc, []string{"ipv4"}, tc.cfgSGs, tc.cfgTags, tc.cfgZones)

			planResp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
				TypeName:         "test_privatelink_vpc_endpoint",
				Config:           identityPlanDynamicValue(t, resObj, cfg),
				PriorState:       identityPlanDynamicValue(t, resObj, prior),
				ProposedNewState: identityPlanDynamicValue(t, resObj, prop),
			})
			if err != nil {
				t.Fatal(err)
			}
			applyResp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
				TypeName:     "test_privatelink_vpc_endpoint",
				Config:       identityPlanDynamicValue(t, resObj, cfg),
				PriorState:   identityPlanDynamicValue(t, resObj, prior),
				PlannedState: planResp.PlannedState,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range applyResp.Diagnostics {
				if d.Severity == tfprotov6.DiagnosticSeverityError {
					t.Fatalf("ApplyResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
				}
			}
			if updateCalls != 1 {
				t.Fatalf("UpdateResource calls = %d, want 1", updateCalls)
			}
			var sawWanted, sawZones bool
			for _, op := range lastPatch {
				p, _ := op["path"].(string)
				if strings.HasPrefix(p, tc.wantPatchPrefix) {
					sawWanted = true
				}
				if strings.HasPrefix(p, "/Zones") {
					sawZones = true
				}
			}
			if !sawWanted {
				t.Fatalf("PatchDocument %v missing expected prefix %q", lastPatch, tc.wantPatchPrefix)
			}
			if sawZones != tc.wantZonePatch {
				t.Fatalf("PatchDocument %v sawZones=%t, want %t", lastPatch, sawZones, tc.wantZonePatch)
			}
		})
	}
}

func TestUpdateVpcEndpointAddFourthZoneOmitsNewIPAndReadsBack(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	resObj, zoneSet, zoneObj := vpcEndpointTestTypes()

	priorZones := []tftypes.Value{
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
	}
	cfgZones := []tftypes.Value{
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-d", "subnet-d", nil, nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", nil, nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", nil, nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", nil, nil),
	}

	var updateCalls int
	var patchJSON string
	beforeProps := `{"Description":"ep","IpAddressVersions":["ipv4"],"SecurityGroupIds":["sg-1"],"Zones":[{"PrivateIpAddress":"10.0.44.254","SubnetId":"subnet-c","ZoneId":"cn-shanghai-c"},{"PrivateIpAddress":"10.0.16.173","SubnetId":"subnet-b","ZoneId":"cn-shanghai-b"},{"PrivateIpAddress":"10.0.1.148","SubnetId":"subnet-a","ZoneId":"cn-shanghai-a"}]}`
	afterProps := `{"Description":"ep","IpAddressVersions":["ipv4"],"SecurityGroupIds":["sg-1"],"Zones":[{"PrivateIpAddress":"10.0.44.254","SubnetId":"subnet-c","ZoneId":"cn-shanghai-c"},{"PrivateIpAddress":"10.0.16.173","SubnetId":"subnet-b","ZoneId":"cn-shanghai-b"},{"PrivateIpAddress":"10.0.1.148","SubnetId":"subnet-a","ZoneId":"cn-shanghai-a"},{"PrivateIpAddress":"10.0.60.9","SubnetId":"subnet-d","ZoneId":"cn-shanghai-d"}]}`

	client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
		var result any
		switch req.URL.Query().Get("Action") {
		case "GetResource":
			props := beforeProps
			if updateCalls > 0 {
				props = afterProps
			}
			result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": props}}
		case "UpdateResource":
			updateCalls++
			var input cloudcontrol.UpdateResourceInput
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(input.PatchDocument)
			patchJSON = string(b)
			result = map[string]any{"OperationStatus": base.SUCCESS, "EventTime": time.Now().UTC().Format(time.RFC3339)}
		default:
			t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
	})

	server := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
	dvEmpty, _ := tfprotov6.NewDynamicValue(tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
	if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &dvEmpty}); err != nil {
		t.Fatal(err)
	}

	prior := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, priorZones)
	cfg := vpcEndpointResVal(resObj, zoneSet, nil, "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)
	prop := vpcEndpointResVal(resObj, zoneSet, "ep-1", "ep", []string{"ipv4"}, []string{"sg-1"}, nil, cfgZones)

	planResp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "test_privatelink_vpc_endpoint",
		Config:           identityPlanDynamicValue(t, resObj, cfg),
		PriorState:       identityPlanDynamicValue(t, resObj, prior),
		ProposedNewState: identityPlanDynamicValue(t, resObj, prop),
	})
	if err != nil {
		t.Fatal(err)
	}
	applyResp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     "test_privatelink_vpc_endpoint",
		Config:       identityPlanDynamicValue(t, resObj, cfg),
		PriorState:   identityPlanDynamicValue(t, resObj, prior),
		PlannedState: planResp.PlannedState,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range applyResp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("ApplyResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
		}
	}
	if updateCalls != 1 {
		t.Fatalf("UpdateResource calls = %d, want 1", updateCalls)
	}
	if !strings.Contains(patchJSON, `"cn-shanghai-d"`) || !strings.Contains(patchJSON, `"subnet-d"`) {
		t.Fatalf("PatchDocument %s missing added zone cn-shanghai-d/subnet-d", patchJSON)
	}
	// Ensure the new zone did not inherit cn-shanghai-c's IP in the patch.
	if strings.Contains(patchJSON, `"10.0.44.254"`) {
		t.Fatalf("PatchDocument %s leaked cn-shanghai-c IP onto added zone", patchJSON)
	}
	newState, err := applyResp.NewState.Unmarshal(resObj)
	if err != nil {
		t.Fatal(err)
	}
	gotZones, _ := privateLinkObjectAttr(newState, plVpcEndpointZonesAttr)
	wantZones := tftypes.NewValue(zoneSet, []tftypes.Value{
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-c", "subnet-c", "10.0.44.254", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-b", "subnet-b", "10.0.16.173", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-a", "subnet-a", "10.0.1.148", nil),
		vpcEndpointZoneVal(zoneObj, "cn-shanghai-d", "subnet-d", "10.0.60.9", nil),
	})
	if !gotZones.Equal(wantZones) {
		t.Fatalf("final readback zones =\n  %s\nwant:\n  %s", gotZones, wantZones)
	}
}

func TestUpdateVpcEndpointExactPatchRegressions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root, set, obj := vpcEndpointTestTypes()
	zone := func(az, subnet, ip, ipv6 any) tftypes.Value {
		return vpcEndpointZoneVal(obj, az, subnet, ip, ipv6)
	}
	a := zone("cn-shanghai-a", "subnet-a", "10.0.0.1", nil)
	b := zone("cn-shanghai-b", "subnet-b", "10.0.1.1", nil)
	c := zone("cn-shanghai-c", "subnet-c", "10.0.2.1", nil)
	aEmpty := zone("cn-shanghai-a", "subnet-a", "10.0.0.1", "")
	aChanged := zone("cn-shanghai-a", "subnet-a", "10.0.0.2", nil)
	aOnly := zone("cn-shanghai-a", nil, nil, nil)
	aAuto := zone("cn-shanghai-a", "subnet-a", nil, nil)
	bAuto := zone("cn-shanghai-b", "subnet-b", nil, nil)
	cAuto := zone("cn-shanghai-c", "subnet-c", nil, nil)
	v4, dual := []string{"ipv4"}, []string{"ipv4", "ipv6"}

	const liveA = `{"ZoneId":"cn-shanghai-a","SubnetId":"subnet-a","PrivateIpAddress":"10.0.0.1"}`
	const liveB = `{"ZoneId":"cn-shanghai-b","SubnetId":"subnet-b","PrivateIpAddress":"10.0.1.1"}`
	const liveC = `{"ZoneId":"cn-shanghai-c","SubnetId":"subnet-c","PrivateIpAddress":"10.0.2.1"}`
	const oldAEmpty = `{"ZoneId":"cn-shanghai-a","SubnetId":"subnet-a","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":""}`
	const oldANull = `{"ZoneId":"cn-shanghai-a","SubnetId":"subnet-a","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":null}`
	const dualAB = `{"ZoneId":"cn-shanghai-a","SubnetId":"subnet-a","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":"fd00::1"},{"ZoneId":"cn-shanghai-b","SubnetId":"subnet-b","PrivateIpAddress":"10.0.1.1","PrivateIpv6Address":"fd00::2"}`
	const newA = `{"ZoneId":"cn-shanghai-a","SubnetId":"subnet-a","PrivateIpAddress":"10.0.0.2"}`

	for _, tc := range []struct {
		name, description       string
		versions                []string
		prior, config, proposed []tftypes.Value
		before, after           string
		wantOps                 []string
	}{
		{
			name: "unchanged imported endpoint with only zone_id", description: "old", versions: v4,
			prior: []tftypes.Value{a}, config: []tftypes.Value{aOnly}, proposed: []tftypes.Value{a},
			before: liveA, after: liveA,
		},
		{
			name: "change description with only zone_id", description: "new", versions: v4,
			prior: []tftypes.Value{a}, config: []tftypes.Value{aOnly}, proposed: []tftypes.Value{a},
			before: liveA, after: liveA, wantOps: []string{"replace /Description"},
		},
		{
			name: "enable dual stack and add one zone when prior IPv6 is empty", description: "old", versions: dual,
			prior: []tftypes.Value{aEmpty}, config: []tftypes.Value{aAuto, bAuto}, proposed: []tftypes.Value{aEmpty, bAuto},
			before: oldAEmpty, after: dualAB,
			wantOps: []string{"add /IpAddressVersions/1", "add /Zones/1"},
		},
		{
			name: "add one zone when live IPv6 is JSON null", description: "old", versions: v4,
			prior: []tftypes.Value{a}, config: []tftypes.Value{aAuto, bAuto}, proposed: []tftypes.Value{a, bAuto},
			before: oldANull, after: liveA + "," + liveB,
			wantOps: []string{"add /Zones/1"},
		},
		{
			name: "edit one IPv4 with config order opposite to live order", description: "old", versions: v4,
			prior: []tftypes.Value{b, a}, config: []tftypes.Value{aChanged, bAuto}, proposed: []tftypes.Value{b, aChanged},
			before: liveB + "," + liveA, after: liveB + "," + newA,
			wantOps: []string{"replace /Zones/1/PrivateIpAddress"},
		},
		{
			name: "edit survivor IPv4 while adding a new zone uses two-stage patch without recreating survivor", description: "old", versions: v4,
			prior: []tftypes.Value{a, b}, config: []tftypes.Value{aChanged, bAuto, cAuto}, proposed: []tftypes.Value{aChanged, b, cAuto},
			before: liveA + "," + liveB, after: newA + "," + liveB + "," + liveC,
			wantOps: []string{"add /Zones/2", "replace /Zones/0/PrivateIpAddress"},
		},
		{
			name: "edit survivor IPv4 while removing another zone uses two-stage patch without recreating survivor", description: "old", versions: v4,
			prior: []tftypes.Value{a, b, c}, config: []tftypes.Value{aChanged, bAuto}, proposed: []tftypes.Value{aChanged, b},
			before: liveA + "," + liveB + "," + liveC, after: newA + "," + liveB,
			wantOps: []string{"remove /Zones/2", "replace /Zones/0/PrivateIpAddress"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ops []string
			var updates int
			var rawPatch []any
			client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
				var result any
				switch req.URL.Query().Get("Action") {
				case "GetResource":
					versions, desc, zones := v4, "old", tc.before
					if updates > 0 {
						versions, desc, zones = tc.versions, tc.description, tc.after
					}
					props, err := json.Marshal(map[string]any{
						"Description":       desc,
						"IpAddressVersions": versions,
						"Zones":             json.RawMessage("[" + zones + "]"),
					})
					if err != nil {
						t.Fatal(err)
					}
					result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": string(props)}}
				case "UpdateResource":
					updates++
					var in cloudcontrol.UpdateResourceInput
					if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
						t.Fatal(err)
					}
					rawPatch = in.PatchDocument
					for _, raw := range in.PatchDocument {
						op, ok := raw.(map[string]any)
						if !ok {
							t.Fatalf("unexpected patch op %T", raw)
						}
						kind, _ := op["op"].(string)
						path, _ := op["path"].(string)
						ops = append(ops, kind+" "+path)
					}
					result = map[string]any{"OperationStatus": base.SUCCESS, "EventTime": time.Now().UTC().Format(time.RFC3339)}
				default:
					t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
			})
			server := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
			empty := identityPlanDynamicValue(t, tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
			if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: empty}); err != nil {
				t.Fatal(err)
			}
			prior := vpcEndpointResVal(root, set, "ep-1", "old", v4, nil, nil, tc.prior)
			cfg := vpcEndpointResVal(root, set, nil, tc.description, tc.versions, nil, nil, tc.config)
			prop := vpcEndpointResVal(root, set, "ep-1", tc.description, tc.versions, nil, nil, tc.proposed)
			plan := planVpcEndpointChange(t, server, root, cfg, prior, prop)
			if tc.wantOps == nil {
				if !plan.Equal(prior) {
					t.Fatalf("expected no change, got %d diff paths", len(filteredPlanDiffPaths(t, plan, prior)))
				}
				return
			}
			apply, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
				TypeName:     "test_privatelink_vpc_endpoint",
				Config:       identityPlanDynamicValue(t, root, cfg),
				PriorState:   identityPlanDynamicValue(t, root, prior),
				PlannedState: identityPlanDynamicValue(t, root, plan),
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range apply.Diagnostics {
				if d.Severity == tfprotov6.DiagnosticSeverityError {
					t.Fatalf("ApplyResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
				}
			}
			if updates != 1 {
				t.Fatalf("UpdateResource calls = %d, want 1", updates)
			}
			slices.Sort(ops)
			if !slices.Equal(ops, tc.wantOps) {
				t.Fatalf("got patch ops %q (raw=%v), want %q", ops, rawPatch, tc.wantOps)
			}
		})
	}
}

func TestVpcEndpointIncompleteConfigAndMonotonicPlanRegressions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root, set, obj := vpcEndpointTestTypes()
	zone := func(az, subnet, ip, ipv6 any) tftypes.Value {
		return vpcEndpointZoneVal(obj, az, subnet, ip, ipv6)
	}
	aEmpty := zone("a", "sa", "10.0.0.1", "")
	bEmpty := zone("b", "sb", "10.0.0.2", "")
	v4 := []string{"ipv4"}

	server := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{})()

	t.Run("single-zone IP-only config produces zero diff", func(t *testing.T) {
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfg := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{zone(nil, nil, "10.0.0.1", nil)})
		prop := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		planned := planVpcEndpointChange(t, server, root, cfg, prior, prop)
		if paths := filteredPlanDiffPaths(t, planned, prior); len(paths) != 0 {
			t.Fatalf("filtered diff paths = %v, want none\nplanned = %s", paths, planned)
		}
	})

	t.Run("single-zone empty object config produces zero diff", func(t *testing.T) {
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfg := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{zone(nil, nil, nil, nil)})
		prop := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		planned := planVpcEndpointChange(t, server, root, cfg, prior, prop)
		if paths := filteredPlanDiffPaths(t, planned, prior); len(paths) != 0 {
			t.Fatalf("filtered diff paths = %v, want none\nplanned = %s", paths, planned)
		}
	})

	t.Run("incomplete or empty-string zone configs degrade safely to Framework plan", func(t *testing.T) {
		// 1. Multi-zone empty object [{}]: Plan succeeds without error (never blocks Crossplane Delete).
		priorTwo := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty, bEmpty})
		cfgEmpty := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{zone(nil, nil, nil, nil)})
		propEmpty := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		plannedEmpty := planVpcEndpointChange(t, server, root, cfgEmpty, priorTwo, propEmpty)
		if plannedEmpty.IsNull() || !plannedEmpty.IsKnown() {
			t.Fatalf("expected valid degraded plan for multi-zone [{}], got %s", plannedEmpty)
		}

		// 2. Empty string zone_id = "" on single zone: degrades safely without stripping SubnetId/IPs.
		priorOne := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfgEmptyStr := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{zone("", nil, nil, nil)})
		propEmptyStr := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{zone("", "sa", "10.0.0.1", "")})
		plannedEmptyStr := planVpcEndpointChange(t, server, root, cfgEmptyStr, priorOne, propEmptyStr)
		gotEmptyStr, _ := privateLinkObjectAttr(plannedEmptyStr, plVpcEndpointZonesAttr)
		wantEmptyStr := tftypes.NewValue(set, []tftypes.Value{zone("", "sa", "10.0.0.1", "")})
		if !gotEmptyStr.Equal(wantEmptyStr) {
			t.Fatalf("empty-string zone_id planned = %s, want %s", gotEmptyStr, wantEmptyStr)
		}

		// 3. Mixed complete (a, sa) + IP-only referencing A's IP: degrades safely instead of assigning A's IP to B.
		cfgMixedIP := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{
			zone("a", "sa", nil, nil),
			zone(nil, nil, "10.0.0.1", nil),
		})
		propMixedIP := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{
			aEmpty,
			zone("b", "sb", "10.0.0.1", ""),
		})
		plannedMixed := planVpcEndpointChange(t, server, root, cfgMixedIP, priorTwo, propMixedIP)
		gotMixed, _ := privateLinkObjectAttr(plannedMixed, plVpcEndpointZonesAttr)
		// Framework plan preserved identically (no heuristic cross-match logic injected).
		wantMixed := tftypes.NewValue(set, []tftypes.Value{aEmpty, zone("b", "sb", "10.0.0.1", "")})
		if !gotMixed.Equal(wantMixed) {
			t.Fatalf("mixed IP degraded planned = %s, want %s", gotMixed, wantMixed)
		}
	})

	t.Run("incomplete identity with apply-time unknown subnet_id degrades consistently across both passes", func(t *testing.T) {
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfgPlan := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{
			zone("a", nil, nil, nil),
			zone(nil, tftypes.UnknownValue, "10.0.0.2", nil),
		})
		propPlan := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{
			aEmpty,
			zone(tftypes.UnknownValue, tftypes.UnknownValue, "10.0.0.2", tftypes.UnknownValue),
		})
		plan1 := planVpcEndpointChange(t, server, root, cfgPlan, prior, propPlan)
		got1, _ := privateLinkObjectAttr(plan1, plVpcEndpointZonesAttr)
		want1 := tftypes.NewValue(set, []tftypes.Value{
			aEmpty,
			zone(tftypes.UnknownValue, tftypes.UnknownValue, "10.0.0.2", tftypes.UnknownValue),
		})
		if !got1.Equal(want1) {
			t.Fatalf("plan pass 1 zones =\n  %s\nwant:\n  %s", got1, want1)
		}

		cfgApply := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{
			zone("a", nil, nil, nil),
			zone(nil, "sa", "10.0.0.2", nil),
		})
		propApply := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{
			aEmpty,
			zone(tftypes.UnknownValue, "sa", "10.0.0.2", tftypes.UnknownValue),
		})
		plan2 := planVpcEndpointChange(t, server, root, cfgApply, prior, propApply)
		got2, _ := privateLinkObjectAttr(plan2, plVpcEndpointZonesAttr)
		want2 := tftypes.NewValue(set, []tftypes.Value{
			aEmpty,
			zone(tftypes.UnknownValue, "sa", "10.0.0.2", tftypes.UnknownValue),
		})
		if !got2.Equal(want2) {
			t.Fatalf("plan pass 2 zones =\n  %s\nwant:\n  %s", got2, want2)
		}
	})

	t.Run("complete identity shape with unknown subnet_id stays monotonic across all apply resolutions", func(t *testing.T) {
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{bEmpty, aEmpty})
		cfgPlan := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{
			zone("a", "sa", nil, nil),
			zone("c", tftypes.UnknownValue, nil, nil),
		})
		propPlan := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{
			zone("a", "sa", "10.0.0.2", ""),
			zone("c", tftypes.UnknownValue, "10.0.0.1", ""),
		})
		plan1 := planVpcEndpointChange(t, server, root, cfgPlan, prior, propPlan)
		got1, _ := privateLinkObjectAttr(plan1, plVpcEndpointZonesAttr)
		// Pass 1 marks all omitted IPs Unknown while identity is unknown.
		want1 := tftypes.NewValue(set, []tftypes.Value{
			zone("a", "sa", tftypes.UnknownValue, tftypes.UnknownValue),
			zone("c", tftypes.UnknownValue, tftypes.UnknownValue, tftypes.UnknownValue),
		})
		if !got1.Equal(want1) {
			t.Fatalf("pass 1 zones =\n  %s\nwant:\n  %s", got1, want1)
		}

		// Pass 2 resolution to new subnet "sc": (a, sa) refines Unknown -> 10.0.0.1, (c, sc) stays Unknown.
		cfgApply := vpcEndpointResVal(root, set, nil, "ep", v4, nil, nil, []tftypes.Value{
			zone("a", "sa", nil, nil),
			zone("c", "sc", nil, nil),
		})
		propApply := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{
			zone("a", "sa", "10.0.0.2", ""),
			zone("c", "sc", "10.0.0.1", ""),
		})
		plan2 := planVpcEndpointChange(t, server, root, cfgApply, prior, propApply)
		got2, _ := privateLinkObjectAttr(plan2, plVpcEndpointZonesAttr)
		want2 := tftypes.NewValue(set, []tftypes.Value{
			zone("a", "sa", "10.0.0.1", ""),
			zone("c", "sc", tftypes.UnknownValue, tftypes.UnknownValue),
		})
		if !got2.Equal(want2) {
			t.Fatalf("pass 2 zones =\n  %s\nwant:\n  %s", got2, want2)
		}
	})

	t.Run("single-zone IP-only config plus description edit emits only description patch", func(t *testing.T) {
		var ops []string
		var updates int
		client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
			var result any
			switch req.URL.Query().Get("Action") {
			case "GetResource":
				desc := "ep"
				if updates > 0 {
					desc = "new"
				}
				props := `{"Description":"` + desc + `","IpAddressVersions":["ipv4"],"Zones":[{"ZoneId":"a","SubnetId":"sa","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":""}]}`
				result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": props}}
			case "UpdateResource":
				updates++
				var in cloudcontrol.UpdateResourceInput
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					t.Fatal(err)
				}
				for _, raw := range in.PatchDocument {
					op := raw.(map[string]any)
					ops = append(ops, op["op"].(string)+" "+op["path"].(string))
				}
				result = map[string]any{"OperationStatus": base.SUCCESS, "EventTime": time.Now().UTC().Format(time.RFC3339)}
			default:
				t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
		})
		srv := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
		empty := identityPlanDynamicValue(t, tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
		if _, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: empty}); err != nil {
			t.Fatal(err)
		}
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfg := vpcEndpointResVal(root, set, nil, "new", v4, nil, nil, []tftypes.Value{zone(nil, nil, "10.0.0.1", nil)})
		prop := vpcEndpointResVal(root, set, "ep-1", "new", v4, nil, nil, []tftypes.Value{aEmpty})
		plan := planVpcEndpointChange(t, srv, root, cfg, prior, prop)
		apply, err := srv.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
			TypeName:     "test_privatelink_vpc_endpoint",
			Config:       identityPlanDynamicValue(t, root, cfg),
			PriorState:   identityPlanDynamicValue(t, root, prior),
			PlannedState: identityPlanDynamicValue(t, root, plan),
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range apply.Diagnostics {
			if d.Severity == tfprotov6.DiagnosticSeverityError {
				t.Fatalf("ApplyResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
			}
		}
		if updates != 1 || !slices.Equal(ops, []string{"replace /Description"}) {
			t.Fatalf("updates=%d ops=%v, want 1 [replace /Description]", updates, ops)
		}
	})
}

func TestUpdateVpcEndpointReplayAndStalePlanIPv6(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root, set, obj := vpcEndpointTestTypes()
	zone := func(az, subnet, ip, ipv6 any) tftypes.Value {
		return vpcEndpointZoneVal(obj, az, subnet, ip, ipv6)
	}
	aEmpty := zone("a", "sa", "10.0.0.1", "")
	aAuto := zone("a", "sa", nil, nil)
	v4, dual := []string{"ipv4"}, []string{"ipv4", "ipv6"}

	t.Run("replayed dual-stack enable succeeds when live IPv6 is empty or allocated", func(t *testing.T) {
		for name, afterIPv6 := range map[string]string{
			"still empty string": "",
			"already allocated":  "fd00::1",
		} {
			t.Run(name, func(t *testing.T) {
				var updateCalls int
				beforeProps := `{"Description":"ep","IpAddressVersions":["ipv4"],"Zones":[{"ZoneId":"a","SubnetId":"sa","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":""}]}`
				afterProps := `{"Description":"ep","IpAddressVersions":["ipv4","ipv6"],"Zones":[{"ZoneId":"a","SubnetId":"sa","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":"` + afterIPv6 + `"}]}`
				client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
					var result any
					switch req.URL.Query().Get("Action") {
					case "GetResource":
						props := beforeProps
						if updateCalls > 0 {
							props = afterProps
						}
						result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": props}}
					case "UpdateResource":
						updateCalls++
						// EventTime > 30s in the past marks the response as a Cloud Control replay.
						result = map[string]any{
							"OperationStatus": base.SUCCESS,
							"EventTime":       time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
						}
					default:
						t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
				})
				srv := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
				empty := identityPlanDynamicValue(t, tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
				if _, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: empty}); err != nil {
					t.Fatal(err)
				}
				prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
				cfg := vpcEndpointResVal(root, set, nil, "ep", dual, nil, nil, []tftypes.Value{aAuto})
				prop := vpcEndpointResVal(root, set, "ep-1", "ep", dual, nil, nil, []tftypes.Value{aEmpty})
				plan := planVpcEndpointChange(t, srv, root, cfg, prior, prop)
				apply, err := srv.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
					TypeName:     "test_privatelink_vpc_endpoint",
					Config:       identityPlanDynamicValue(t, root, cfg),
					PriorState:   identityPlanDynamicValue(t, root, prior),
					PlannedState: identityPlanDynamicValue(t, root, plan),
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, d := range apply.Diagnostics {
					if d.Severity == tfprotov6.DiagnosticSeverityError {
						t.Fatalf("ApplyResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
					}
				}
				if updateCalls != 1 {
					t.Fatalf("UpdateResource calls = %d, want 1 (no unnecessary retry)", updateCalls)
				}
				newState, err := apply.NewState.Unmarshal(root)
				if err != nil {
					t.Fatal(err)
				}
				gotZones, _ := privateLinkObjectAttr(newState, plVpcEndpointZonesAttr)
				wantZones := tftypes.NewValue(set, []tftypes.Value{zone("a", "sa", "10.0.0.1", afterIPv6)})
				if !gotZones.Equal(wantZones) {
					t.Fatalf("final zones = %s, want %s", gotZones, wantZones)
				}
			})
		}
	})

	t.Run("replayed dual-stack enable still fails strictly when explicit private_ipv_6_address mismatches", func(t *testing.T) {
		var updateCalls int
		beforeProps := `{"Description":"ep","IpAddressVersions":["ipv4"],"Zones":[{"ZoneId":"a","SubnetId":"sa","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":""}]}`
		afterProps := `{"Description":"ep","IpAddressVersions":["ipv4","ipv6"],"Zones":[{"ZoneId":"a","SubnetId":"sa","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":"fd00::1"}]}`
		client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
			var result any
			switch req.URL.Query().Get("Action") {
			case "GetResource":
				props := beforeProps
				if updateCalls > 0 {
					props = afterProps
				}
				result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": props}}
			case "UpdateResource":
				updateCalls++
				result = map[string]any{
					"OperationStatus": base.SUCCESS,
					"EventTime":       time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
				}
			default:
				t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
		})
		srv := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
		empty := identityPlanDynamicValue(t, tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
		if _, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: empty}); err != nil {
			t.Fatal(err)
		}
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfg := vpcEndpointResVal(root, set, nil, "ep", dual, nil, nil, []tftypes.Value{zone("a", "sa", nil, "fd00::2")})
		prop := vpcEndpointResVal(root, set, "ep-1", "ep", dual, nil, nil, []tftypes.Value{zone("a", "sa", "10.0.0.1", "fd00::2")})
		plan := planVpcEndpointChange(t, srv, root, cfg, prior, prop)
		apply, err := srv.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
			TypeName:     "test_privatelink_vpc_endpoint",
			Config:       identityPlanDynamicValue(t, root, cfg),
			PriorState:   identityPlanDynamicValue(t, root, prior),
			PlannedState: identityPlanDynamicValue(t, root, plan),
		})
		if err != nil {
			t.Fatal(err)
		}
		sawErr := false
		for _, d := range apply.Diagnostics {
			if d.Severity == tfprotov6.DiagnosticSeverityError && strings.Contains(d.Detail, "different from both the baseline and the plan") {
				sawErr = true
			}
		}
		if !sawErr {
			t.Fatalf("expected strict replay mismatch error for explicit IPv6, got diagnostics = %+v", apply.Diagnostics)
		}
	})

	t.Run("stale plan when live cloud already enabled IPv6 and allocated address emits zero writes", func(t *testing.T) {
		var updateCalls int
		alreadyDualProps := `{"Description":"ep","IpAddressVersions":["ipv4","ipv6"],"Zones":[{"ZoneId":"a","SubnetId":"sa","PrivateIpAddress":"10.0.0.1","PrivateIpv6Address":"fd00::1"}]}`
		client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
			var result any
			switch req.URL.Query().Get("Action") {
			case "GetResource":
				result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "ep-1", "Properties": alreadyDualProps}}
			case "UpdateResource":
				updateCalls++
				t.Fatalf("unexpected UpdateResource call when live cloud already matches stale plan")
			default:
				t.Fatalf("unexpected Cloud Control action %q", req.URL.Query().Get("Action"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
		})
		srv := providerserver.NewProtocol6(vpcEndpointPlanTestProvider{ccClient: client})()
		empty := identityPlanDynamicValue(t, tftypes.Object{}, tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{}))
		if _, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: empty}); err != nil {
			t.Fatal(err)
		}
		prior := vpcEndpointResVal(root, set, "ep-1", "ep", v4, nil, nil, []tftypes.Value{aEmpty})
		cfg := vpcEndpointResVal(root, set, nil, "ep", dual, nil, nil, []tftypes.Value{aAuto})
		prop := vpcEndpointResVal(root, set, "ep-1", "ep", dual, nil, nil, []tftypes.Value{aEmpty})
		plan := planVpcEndpointChange(t, srv, root, cfg, prior, prop)
		apply, err := srv.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
			TypeName:     "test_privatelink_vpc_endpoint",
			Config:       identityPlanDynamicValue(t, root, cfg),
			PriorState:   identityPlanDynamicValue(t, root, prior),
			PlannedState: identityPlanDynamicValue(t, root, plan),
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range apply.Diagnostics {
			if d.Severity == tfprotov6.DiagnosticSeverityError {
				t.Fatalf("ApplyResourceChange() diagnostic = %s: %s", d.Summary, d.Detail)
			}
		}
		if updateCalls != 0 {
			t.Fatalf("UpdateResource calls = %d, want 0", updateCalls)
		}
		newState, err := apply.NewState.Unmarshal(root)
		if err != nil {
			t.Fatal(err)
		}
		gotZones, _ := privateLinkObjectAttr(newState, plVpcEndpointZonesAttr)
		wantZones := tftypes.NewValue(set, []tftypes.Value{zone("a", "sa", "10.0.0.1", "fd00::1")})
		if !gotZones.Equal(wantZones) {
			t.Fatalf("final zones = %s, want %s", gotZones, wantZones)
		}
	})
}
