// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package generic

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/base"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	tfcloudcontrol "github.com/volcengine/terraform-provider-volcenginecc/internal/service/cloudcontrol"
)

type updateTestProvider struct {
	tfcloudcontrol.Provider
	client *cloudcontrol.CloudControl
}

func (p updateTestProvider) CloudControlAPIClient(context.Context) *cloudcontrol.CloudControl {
	return p.client
}

func (updateTestProvider) Region(context.Context) string { return "cn-beijing" }

func TestUpdateReplayedSuccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := schema.Schema{Attributes: map[string]schema.Attribute{
		"id":          schema.StringAttribute{Computed: true},
		"update_time": schema.StringAttribute{Computed: true},
		"policy":      schema.StringAttribute{Optional: true},
		"lifecycle_config": schema.SetNestedAttribute{
			Optional: true,
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"lifecycle_rule_id": schema.StringAttribute{Optional: true},
				"prefix":            schema.StringAttribute{Optional: true},
			}},
		},
	}}
	bucket := func(raw string) tftypes.Value {
		t.Helper()
		v, err := tftypes.ValueFromJSON([]byte(raw), s.Type().TerraformType(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	prior := bucket(`{"id":"bucket","update_time":"2026-12-21T00:00:00Z","lifecycle_config":[{"lifecycle_rule_id":"a"},{"lifecycle_rule_id":"b"}]}`)
	plan := bucket(`{"id":"bucket","update_time":"2026-12-21T00:00:00Z","lifecycle_config":[{"lifecycle_rule_id":"b"}]}`)
	const baseline = `{"Lifecycle":[{"LifecycleRuleId":"a"},{"LifecycleRuleId":"b"}],"UpdateTime":"2026-12-21T00:00:00Z"}`
	const target = `{"Lifecycle":[{"LifecycleRuleId":"b"}],"UpdateTime":"2026-12-21T00:00:05Z"}`
	stable := tfcloudcontrol.UpdateOperationToken(volcengineTOSBucketType, "bucket",
		`{"Lifecycle":[{"LifecycleRuleId":"a"},{"LifecycleRuleId":"b"}]}`,
		`{"Lifecycle":[{"LifecycleRuleId":"b"}]}`)

	for _, tc := range []struct {
		name, live string
		updates    int
		drift      bool
	}{
		{"baseline", baseline, 2, false},
		{"baseline with changed readonly fields", `{"Lifecycle":[{"LifecycleRuleId":"a"},{"LifecycleRuleId":"b"}],"UpdateTime":"2026-12-21T00:00:09Z","CreationDate":"2026-12-21T00:00:00Z","ExtranetEndpoint":"tos-cn-shanghai.volces.com"}`, 2, false},
		{"already applied", target, 1, false},
		{"already applied with readonly fields", `{"Lifecycle":[{"LifecycleRuleId":"b"}],"UpdateTime":"2026-12-21T00:00:09Z","CreationDate":"2026-12-21T00:00:00Z","ExtranetEndpoint":"tos-cn-shanghai.volces.com"}`, 1, false},
		{"cosmetic prefix", `{"Lifecycle":[{"Prefix":"","LifecycleRuleId":"b"}],"UpdateTime":"2026-12-21T00:00:05Z"}`, 1, false},
		{"drift", `{"Lifecycle":[{"LifecycleRuleId":"c"}]}`, 1, true},
		{"reordered baseline", `{"Lifecycle":[{"LifecycleRuleId":"b"},{"LifecycleRuleId":"a"}]}`, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads int
			var tokens []string
			client := newLocalCloudControlClient(t, func(w http.ResponseWriter, req *http.Request) {
				var result any
				switch req.URL.Query().Get("Action") {
				case "GetResource":
					reads++
					live := baseline
					if reads > 1 {
						live = tc.live
					}
					result = map[string]any{"ResourceDescription": map[string]any{"Identifier": "bucket", "Properties": live}}
				case "UpdateResource":
					var input cloudcontrol.UpdateResourceInput
					if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(input.PatchDocument, []any{map[string]any{"op": "remove", "path": "/Lifecycle/0"}}) {
						t.Fatal("expected a single remove at the first lifecycle index")
					}
					tokens = append(tokens, *input.ClientToken)
					when := time.Now()
					if len(tokens) == 1 {
						// Verify recent (<60s) synchronous SUCCESS still triggers live state check.
						when = when.Add(-10 * time.Second)
					}
					result = map[string]any{"OperationStatus": base.SUCCESS, "EventTime": when.UTC().Format(time.RFC3339)}
				default:
					t.Fatal("unexpected Cloud Control operation")
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"Result": result})
			})
			r := genericResource{ccTypeName: volcengineTOSBucketType, tfSchema: s, provider: updateTestProvider{client: client}}
			if err := resourceWithAttributeNameMap(map[string]string{
				"update_time": "UpdateTime", "lifecycle_config": "Lifecycle", "lifecycle_rule_id": "LifecycleRuleId", "prefix": "Prefix", "policy": "Policy",
			})(&r); err != nil {
				t.Fatal(err)
			}
			req := resource.UpdateRequest{State: tfsdk.State{Schema: s, Raw: prior}, Plan: tfsdk.Plan{Schema: s, Raw: plan}}
			resp := resource.UpdateResponse{State: req.State}
			r.Update(ctx, req, &resp)

			if resp.Diagnostics.HasError() != tc.drift {
				t.Fatalf("unexpected update diagnostics: %v", resp.Diagnostics)
			}
			if reads != 2 || len(tokens) != tc.updates {
				t.Fatalf("reads = %d, updates = %d, want 2 and %d", reads, len(tokens), tc.updates)
			}
			if tokens[0] != stable || (len(tokens) == 2 && (tokens[1] == stable || len(tokens[1]) != 32)) {
				t.Fatal("expected the stable token first and a fresh token for resubmission")
			}
			if tc.drift {
				if !strings.Contains(resp.Diagnostics[0].Detail(), "replan") || !resp.State.Raw.Equal(prior) {
					t.Fatal("drift must leave state untouched and request a new plan")
				}
			} else if !resp.State.Raw.Equal(plan) {
				t.Fatal("successful update did not finalize planned state")
			}
		})
	}
}

func TestStripNestedComputedOnlyAndWriteOnlyFields(t *testing.T) {
	t.Parallel()
	s := schema.Schema{Attributes: map[string]schema.Attribute{
		"description": schema.StringAttribute{Optional: true},
		"secret":      schema.StringAttribute{Optional: true},
		"node_config": schema.SingleNestedAttribute{
			Optional: true,
			Attributes: map[string]schema.Attribute{
				"name": schema.StringAttribute{Optional: true},
				"security": schema.SingleNestedAttribute{
					Optional: true,
					Attributes: map[string]schema.Attribute{
						"security_strategy_enabled": schema.BoolAttribute{Computed: true},
					},
				},
			},
		},
	}}
	r := genericResource{
		tfSchema:               s,
		writeOnlyPropertyPaths: []string{"/properties/Secret"},
	}
	if err := resourceWithAttributeNameMap(map[string]string{
		"description":               "Description",
		"secret":                    "Secret",
		"node_config":               "NodeConfig",
		"name":                      "Name",
		"security":                  "Security",
		"security_strategy_enabled": "SecurityStrategyEnabled",
	})(&r); err != nil {
		t.Fatal(err)
	}

	docA := `{"Description":"a","Secret":"v1","NodeConfig":{"Name":"np","Security":{"SecurityStrategyEnabled":false}}}`
	docB := `{"Description":"a","Secret":"v1","NodeConfig":{"Name":"np","Security":{"SecurityStrategyEnabled":true}}}`
	gotA, err := r.stripComputedOnlyFields(docA)
	if err != nil {
		t.Fatal(err)
	}
	gotB, err := r.stripComputedOnlyFields(docB)
	if err != nil {
		t.Fatal(err)
	}
	if gotA != gotB || !strings.Contains(gotA, `"Secret":"v1"`) || strings.Contains(gotA, "SecurityStrategyEnabled") {
		t.Fatalf("stripComputedOnlyFields mismatch: gotA=%s gotB=%s", gotA, gotB)
	}

	cmp, err := r.stripReplayComparisonFields(docA)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmp, "Secret") || strings.Contains(cmp, "SecurityStrategyEnabled") {
		t.Fatalf("stripReplayComparisonFields must strip both write-only and nested computed-only fields: %s", cmp)
	}
}

func TestPropertyPathToAttributePath(t *testing.T) {
	testCases := []struct {
		TestName      string
		PropertyPath  string
		ExpectedError bool
		ExpectedValue path.Path
	}{
		{
			TestName:      "empty property path",
			ExpectedError: true,
		},
		{
			TestName:      "no seperators",
			PropertyPath:  "test",
			ExpectedError: true,
		},
		{
			TestName:      "just root",
			PropertyPath:  "/properties",
			ExpectedError: true,
		},
		{
			TestName:      "invalid root",
			PropertyPath:  "/definitions/BasicAuthParameters/Password",
			ExpectedError: true,
		},
		{
			TestName:      "one path segment",
			PropertyPath:  "/properties/Tags",
			ExpectedValue: path.Root("tags"),
		},
		{
			TestName:      "two path segments",
			PropertyPath:  "/properties/BasicAuthParameters/Password",
			ExpectedValue: path.Root("basic_auth_parameters").AtName("password"),
		},
		{
			TestName:      "empty segment",
			PropertyPath:  "/properties//Password",
			ExpectedError: true,
		},
		{
			TestName:      "segment with *",
			PropertyPath:  "/properties/Actions/*/AuthenticateOidcConfig/ClientSecret",
			ExpectedError: true,
		},
	}

	rt := genericResource{
		ccToTfNameMap: map[string]string{
			"BasicAuthParameters": "basic_auth_parameters",
			"Password":            "password",
			"Tags":                "tags",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.TestName, func(t *testing.T) {
			attributePath, err := rt.propertyPathToAttributePath(testCase.PropertyPath)

			if err == nil && testCase.ExpectedError {
				t.Fatalf("expected error from propertyPathToAttributePath")
			}

			if err != nil && !testCase.ExpectedError {
				t.Fatalf("unexpected error from propertyPathToAttributePath: %s", err)
			}

			if err == nil && !attributePath.Equal(testCase.ExpectedValue) {
				t.Errorf("got: %s, expected: %s", attributePath, testCase.ExpectedValue)
			}
		})
	}
}

func TestResourceWithCollectionIdentitiesLastCallWins(t *testing.T) {
	t.Parallel()

	first := []CollectionIdentity{{
		PropertyPath:    "/First",
		IdentifierPaths: []string{"/Id"},
		UniqueItems:     true,
	}}
	last := []CollectionIdentity{{
		PropertyPath:    "/Last",
		IdentifierPaths: []string{"/Name", "/Scope"},
	}}

	resource := &genericResource{}
	for _, option := range (ResourceOptions{}).
		WithCollectionIdentities(first).
		WithCollectionIdentities(last) {
		if err := option(resource); err != nil {
			t.Fatalf("applying collection identity option: %v", err)
		}
	}

	if !reflect.DeepEqual(resource.collectionIdentities, last) {
		t.Fatalf("collectionIdentities = %#v, want %#v", resource.collectionIdentities, last)
	}

	last[0].PropertyPath = "/Mutated"
	if resource.collectionIdentities[0].PropertyPath != "/Last" {
		t.Fatalf("collectionIdentities aliases caller slice: %#v", resource.collectionIdentities)
	}
}
