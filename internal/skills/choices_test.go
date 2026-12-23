package skills

import "testing"

func TestChoices(t *testing.T) {
	var c Choices
	all := []Skill{{Name: "one"}, {Name: "two"}}
	if got := c.Filter("/p", all); len(got) != 2 {
		t.Fatal(got)
	}
	for _, v := range []struct {
		project string
		on      bool
	}{{"", false}, {"/p", true}, {"/q", false}} {
		if err := c.Set(v.project, "one", v.on); err != nil {
			t.Fatal(err)
		}
	}
	if !c.Enabled("/p", "one") || c.Enabled("/q", "one") || c.Enabled("/r", "one") || c.Enabled("", "one") || !c.Enabled("/q", "two") {
		t.Fatal(c)
	}
	if got := c.Filter("/q", all); len(got) != 1 || got[0].Name != "two" {
		t.Fatal(got)
	}
	if c.Set("", "Not Valid", true) == nil {
		t.Fatal("accepted an invalid name")
	}
}
