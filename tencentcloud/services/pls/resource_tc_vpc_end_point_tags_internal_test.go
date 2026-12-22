package pls

import (
	"context"
	"errors"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	vpc "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/vpc/v20170312"
)

func TestReadVpcEndPointTags(t *testing.T) {
	unexpected := func(string) (map[string]string, error) {
		t.Fatal("must not query Tag API when TagSet is present")
		return nil, nil
	}
	k, v := "component", "ticdc"
	tags, err := readVpcEndPointTags([]*vpc.Tag{{Key: &k, Value: &v}}, unexpected)
	if err != nil || tags[k] != v {
		t.Fatalf("TagSet: %v, %v", tags, err)
	}
	tags, err = readVpcEndPointTags([]*vpc.Tag{}, unexpected)
	if err != nil || tags == nil || len(tags) != 0 {
		t.Fatalf("empty TagSet: %v, %v", tags, err)
	}
	for _, bad := range []*vpc.Tag{nil, {Key: &k}, {Value: &v}} {
		if _, err := readVpcEndPointTags([]*vpc.Tag{bad}, unexpected); err == nil {
			t.Fatal("malformed tag must not clear state")
		}
	}
	tags, err = readVpcEndPointTags(nil, func(prefix string) (map[string]string, error) {
		if prefix != "vpce" {
			t.Fatalf("unexpected prefix %q", prefix)
		}
		return map[string]string{k: v}, nil
	})
	if err != nil || tags[k] != v {
		t.Fatalf("fallback: %v, %v", tags, err)
	}
	want := errors.New("lookup failed")
	_, err = readVpcEndPointTags(nil, func(string) (map[string]string, error) { return nil, want })
	if !errors.Is(err, want) {
		t.Fatalf("lookup error: %v", err)
	}
}

func TestVpcEndPointSchemaTags(t *testing.T) {
	resource := ResourceTencentCloudVpcEndPoint()
	tagsSchema, ok := resource.Schema["tags"]
	if !ok {
		t.Fatal("tencentcloud_vpc_end_point schema does not contain tags")
	}
	if tagsSchema.Type != schema.TypeMap {
		t.Fatalf("tags type = %v, want TypeMap", tagsSchema.Type)
	}
	if !tagsSchema.Optional {
		t.Fatal("tags should be Optional")
	}
	if tagsSchema.Required || tagsSchema.Computed {
		t.Fatalf("tags Required=%v Computed=%v, want both false", tagsSchema.Required, tagsSchema.Computed)
	}
	if tagsSchema.ForceNew {
		t.Fatal("tags must not be ForceNew")
	}
	elem, ok := tagsSchema.Elem.(*schema.Schema)
	if !ok || elem.Type != schema.TypeString {
		t.Fatalf("tags Elem = %#v, want string schema", tagsSchema.Elem)
	}
	if tagsSchema.Description != "Tags of endpoint." {
		t.Fatalf("tags description = %q, want %q", tagsSchema.Description, "Tags of endpoint.")
	}
}

func TestEndPointTagsToSDK(t *testing.T) {
	got := endPointTagsToSDK(map[string]string{
		"env":  "prod",
		"team": "tke",
	})
	if len(got) != 2 {
		t.Fatalf("endPointTagsToSDK() returned %d tags, want 2", len(got))
	}
	seen := make(map[string]string, len(got))
	for _, tag := range got {
		if tag == nil || tag.Key == nil || tag.Value == nil {
			t.Fatalf("endPointTagsToSDK() returned nil tag/key/value: %#v", tag)
		}
		seen[*tag.Key] = *tag.Value
	}
	if seen["env"] != "prod" || seen["team"] != "tke" {
		t.Fatalf("endPointTagsToSDK() = %#v, want env=prod team=tke", seen)
	}

	if empty := endPointTagsToSDK(nil); len(empty) != 0 {
		t.Fatalf("endPointTagsToSDK(nil) = %#v, want empty", empty)
	}
}

func TestModifyVpcEndPointTags(t *testing.T) {
	tests := []struct {
		name        string
		oldTags     map[string]interface{}
		newTags     map[string]interface{}
		wantCalled  bool
		wantReplace map[string]string
		wantDelete  []string
	}{
		{
			name:       "add and update tags",
			oldTags:    map[string]interface{}{"env": "dev", "keep": "x"},
			newTags:    map[string]interface{}{"env": "prod", "keep": "x", "team": "tke"},
			wantCalled: true,
			wantReplace: map[string]string{
				"env":  "prod",
				"team": "tke",
			},
			wantDelete: []string{},
		},
		{
			name:        "delete tag",
			oldTags:     map[string]interface{}{"env": "dev"},
			newTags:     map[string]interface{}{},
			wantCalled:  true,
			wantReplace: map[string]string{},
			wantDelete:  []string{"env"},
		},
		{
			name:       "no change skips api call",
			oldTags:    map[string]interface{}{"env": "prod"},
			newTags:    map[string]interface{}{"env": "prod"},
			wantCalled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeEndPointTagService{}
			err := modifyVpcEndPointTags(context.Background(), fake, "ap-guangzhou", "vpce-123", tt.oldTags, tt.newTags)
			if err != nil {
				t.Fatalf("modifyVpcEndPointTags() error = %v", err)
			}
			if fake.called != tt.wantCalled {
				t.Fatalf("ModifyTags called = %v, want %v", fake.called, tt.wantCalled)
			}
			if !tt.wantCalled {
				return
			}
			if fake.resourceName != "qcs::vpc:ap-guangzhou:uin/:vpce/vpce-123" {
				t.Fatalf("resourceName = %q", fake.resourceName)
			}
			if len(fake.replaceTags) != len(tt.wantReplace) {
				t.Fatalf("replaceTags = %#v, want %#v", fake.replaceTags, tt.wantReplace)
			}
			for k, v := range tt.wantReplace {
				if fake.replaceTags[k] != v {
					t.Fatalf("replaceTags[%q] = %q, want %q", k, fake.replaceTags[k], v)
				}
			}
			if len(fake.deleteKeys) != len(tt.wantDelete) {
				t.Fatalf("deleteKeys = %#v, want %#v", fake.deleteKeys, tt.wantDelete)
			}
			for i, key := range tt.wantDelete {
				if fake.deleteKeys[i] != key {
					t.Fatalf("deleteKeys[%d] = %q, want %q", i, fake.deleteKeys[i], key)
				}
			}
		})
	}
}

func TestModifyVpcEndPointTagsPropagatesError(t *testing.T) {
	expected := errors.New("modify tags failed")
	fake := &fakeEndPointTagService{err: expected}
	err := modifyVpcEndPointTags(
		context.Background(),
		fake,
		"ap-guangzhou",
		"vpce-123",
		map[string]interface{}{},
		map[string]interface{}{"env": "prod"},
	)
	if !errors.Is(err, expected) {
		t.Fatalf("modifyVpcEndPointTags() error = %v, want %v", err, expected)
	}
}

type fakeEndPointTagService struct {
	called       bool
	resourceName string
	replaceTags  map[string]string
	deleteKeys   []string
	err          error
}

func (f *fakeEndPointTagService) ModifyTags(
	_ context.Context,
	resourceName string,
	replaceTags map[string]string,
	deleteKeys []string,
) error {
	f.called = true
	f.resourceName = resourceName
	f.replaceTags = replaceTags
	f.deleteKeys = deleteKeys
	return f.err
}
