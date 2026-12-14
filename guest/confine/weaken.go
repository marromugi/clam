//go:build linux

package confine

// weaken names the one mechanism this build leaves out. Only a test's build
// sets it, through linuxbuild.Weaken, to show that the test notices.
var weaken string

func leftOut(mechanism string) bool { return weaken == mechanism }
