package mount

import (
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestResolveRemoteRcloneSyntax(t *testing.T) {
	storages := []model.Storage{
		{MountPath: "/cloud", Driver: "webdav"},
		{MountPath: "/media", Driver: "local"},
		{MountPath: "/nested/share", Driver: "s3"},
	}
	tests := []struct {
		remote  string
		mount   string
		sub     string
		wantErr bool
	}{
		{"cloud:", "/cloud", "/", false},
		{"cloud:docs/2026", "/cloud", "/docs/2026", false},
		{"CLOUD:docs", "/cloud", "/docs", false},
		{"cloud:\\docs\\x", "/cloud", "/docs/x", false},
		{"nested/share:folder", "/nested/share", "/folder", false},
		{"/cloud/docs/a", "/cloud", "/docs/a", false},
		{"/cloud:docs", "/cloud", "/docs", false},
		{"/CLOUD/docs/A", "/cloud", "/docs/A", false},
		{"/media", "/media", "/", false},
		{"/nested/share/folder", "/nested/share", "/folder", false},
		{"/cloud/2026:archive", "/cloud", "/2026:archive", false},
		{"/cloud/docs/a:b", "/cloud", "/docs/a:b", false},
		{"unknown:", "", "", true},
		{"localhost:/x", "", "", true},
		{"/missing/path", "", "", true},
		{"/cloud/../media", "/media", "/", false},
		{"cloud:../media", "/cloud", "/media", false},
		{"/cloud/../media", "/media", "/", false},
		{"", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.remote, func(t *testing.T) {
			got, err := ResolveRemote(tt.remote, storages)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ResolveRemote(%q) succeeded: %+v", tt.remote, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveRemote(%q): %v", tt.remote, err)
			}
			if got.Storage.MountPath != tt.mount || got.SubPath != tt.sub {
				t.Fatalf("ResolveRemote(%q) = mount %q sub %q, want %q %q", tt.remote, got.Storage.MountPath, got.SubPath, tt.mount, tt.sub)
			}
		})
	}
}

func TestResolveRemoteRootStorageAndSingleEmptyRemote(t *testing.T) {
	root := []model.Storage{{MountPath: "/", Driver: "local"}}
	got, err := ResolveRemote("root:dir", root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Storage.MountPath != "/" || got.SubPath != "/dir" {
		t.Fatalf("unexpected resolution: %+v", got)
	}
	got, err = ResolveRemote(":dir", root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Storage.MountPath != "/" || got.SubPath != "/dir" {
		t.Fatalf("unexpected empty-remote resolution: %+v", got)
	}
	if _, err := ResolveRemote(":dir", []model.Storage{{MountPath: "/a"}, {MountPath: "/b"}}); err == nil {
		t.Fatal("empty remote with two storages should fail")
	}
}

func TestResolveRemoteAbsolutePrefersExactCase(t *testing.T) {
	storages := []model.Storage{{MountPath: "/cloud", Driver: "local"}, {MountPath: "/Cloud", Driver: "local"}}
	for _, tc := range []struct{ remote, mount, sub string }{
		{"/Cloud/doc", "/Cloud", "/doc"},
		{"/cloud/doc", "/cloud", "/doc"},
	} {
		got, err := ResolveRemote(tc.remote, storages)
		if err != nil {
			t.Fatalf("ResolveRemote(%q): %v", tc.remote, err)
		}
		if got.Storage.MountPath != tc.mount || got.SubPath != tc.sub {
			t.Fatalf("ResolveRemote(%q) = %q %q, want %q %q", tc.remote, got.Storage.MountPath, got.SubPath, tc.mount, tc.sub)
		}
	}
}

func TestResolveRemoteDisabledAndHints(t *testing.T) {
	storages := []model.Storage{{MountPath: "/disabled", Driver: "local", Disabled: true}, {MountPath: "/live", Driver: "local"}}
	_, err := ResolveRemote("disabled:", storages)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled error, got %v", err)
	}
	_, err = ResolveRemote("live:", []model.Storage{storages[0], storages[1]})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, err = ResolveRemote("nope:", []model.Storage{{MountPath: "/z"}, {MountPath: "/a"}})
	if err == nil || !strings.Contains(err.Error(), "a, z") {
		t.Fatalf("expected available names in error, got %v", err)
	}
}

func TestResolveRemotePreservesTrailingSpaceAlias(t *testing.T) {
	storages := []model.Storage{{MountPath: "/drive", Driver: "local"}}
	for _, tc := range []struct {
		remote string
		sub    string
	}{
		{"/drive/foo/.. ", "/foo/.. "},
		{"drive:foo/.. ", "/foo/.. "},
		{"/drive/foo/.. /", "/foo/.. "},
		{"  /drive/foo/..  \t", "/foo/..  "},
	} {
		got, err := ResolveRemote(tc.remote, storages)
		if err != nil {
			t.Fatalf("ResolveRemote(%q): %v", tc.remote, err)
		}
		if got.SubPath != tc.sub {
			t.Fatalf("ResolveRemote(%q) sub=%q, want %q", tc.remote, got.SubPath, tc.sub)
		}
	}
}
