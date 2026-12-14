package deploy

import "testing"

func TestAppHost(t *testing.T) {
	for _, c := range []struct{ domain, want string }{
		{"", "blog.localhost"},
		{"mainship.site", "blog.mainship.site"},
	} {
		if got := AppHost("blog", c.domain); got != c.want {
			t.Errorf("AppHost(%q, %q) = %q, want %q", "blog", c.domain, got, c.want)
		}
	}
}
