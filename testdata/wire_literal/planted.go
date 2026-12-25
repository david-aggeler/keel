// Package fixture plants every wire-field string-literal form that
// TestNoWireFieldAssignedFromStringLiteral must report. Each reported line
// carries a trailing want marker; unmarked lines must not be reported.
package fixture

import (
	"github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/vscode"
)

var keyedValue = vscode.RunEvent{Event: "keyed"} // want

var valueElement = []vscode.RunEvent{{Event: "value_element"}} // want

var pointerElement = []*vscode.RunEvent{{Event: "pointer_element"}} // want

var mapPointerElement = map[string]*vscode.Finding{"k": {Severity: "map_pointer"}} // want

var addressOf = &vscode.Condition{Kind: "address_of"} // want

var killReason = exec.Result{KillReason: "kill_reason"} // want

var typedConstant = vscode.RunEvent{Event: vscode.RunEventKindRunStarted}

var untypedField = vscode.RunEvent{Message: "free text"}

func selectorAssignment(e *vscode.RunEvent) {
	e.Source = "selector" // want
	e.Message = "free text"
}
