// cspell:ignore subtest Xcase
package single

import "testing"

func TestA(t *testing.T) {
	t.Run("sub.case", func(t *testing.T) { t.Log("selected literal subtest") })
	t.Run("subXcase", func(t *testing.T) { t.Log("other subtest") })
}
func TestAB(t *testing.T)   { t.Fatal("TestAB must not run") }
func TestFail(t *testing.T) { t.Fatal("selected failure") }
