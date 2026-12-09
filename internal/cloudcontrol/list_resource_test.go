// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0

package cloudcontrol

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/volcengine/volcengine-go-sdk/volcengine"
)

func TestListResourceInputFilterJSONMarshaling(t *testing.T) {
	t.Parallel()

	withoutFilter, err := json.Marshal(&ListResourceInput{
		TypeName:   volcengine.String("Volcengine::VKE::NodePool"),
		RegionID:   volcengine.String("cn-beijing"),
		MaxResults: 20,
	})
	if err != nil {
		t.Fatalf("json.Marshal(withoutFilter): %v", err)
	}
	if strings.Contains(string(withoutFilter), `"Filter"`) {
		t.Fatalf("nil Filter must be omitted from JSON body, got %s", withoutFilter)
	}

	filter := map[string]any{
		"ClusterId": "cd-1",
		"Name":      "pool-admin",
	}
	withFilter, err := json.Marshal(&ListResourceInput{
		TypeName:   volcengine.String("Volcengine::VKE::NodePool"),
		RegionID:   volcengine.String("cn-beijing"),
		MaxResults: 20,
		Filter:     &filter,
	})
	if err != nil {
		t.Fatalf("json.Marshal(withFilter): %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(withFilter, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(withFilter): %v", err)
	}
	gotFilter, ok := decoded["Filter"].(map[string]any)
	if !ok || gotFilter["ClusterId"] != "cd-1" || gotFilter["Name"] != "pool-admin" {
		t.Fatalf("decoded Filter = %#v, want ClusterId=cd-1 Name=pool-admin", decoded["Filter"])
	}
}
