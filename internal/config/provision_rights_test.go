package config

import "testing"

// ask_decision of a provisioned client: a missing key stays nil (the caller
// reads that as on), an explicit false stays false.
func TestAskDecisionDefaultProvision(t *testing.T) {
	c, err := Parse([]byte("provision:\n  clients:\n    a: {token_file: /x/a}\n    b: {token_file: /x/b, ask_decision: false}\n    c: {token_file: /x/c, ask_decision: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cl := c.Provision.Clients
	if len(cl) != 3 {
		t.Fatalf("clients: %+v", cl)
	}
	if cl["a"].AskDecision != nil {
		t.Errorf("missing key: %v, want nil (on)", *cl["a"].AskDecision)
	}
	if cl["b"].AskDecision == nil || *cl["b"].AskDecision {
		t.Errorf("false: %v", cl["b"].AskDecision)
	}
	if cl["c"].AskDecision == nil || !*cl["c"].AskDecision {
		t.Errorf("true: %v", cl["c"].AskDecision)
	}
}

func TestReconcilePermissionsOption(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || c.Provision.ReconcilePermissions {
		t.Fatalf("default: %v %v, want off", err, c.Provision.ReconcilePermissions)
	}
	c, err = Parse([]byte("provision:\n  reconcile_permissions: true\n"))
	if err != nil || !c.Provision.ReconcilePermissions {
		t.Fatalf("true: %v %v", err, c)
	}
	if _, err := Parse([]byte("provision:\n  reconcile_permissions: maybe\n")); err == nil {
		t.Error("a value that is no boolean was accepted")
	}
}

func TestReadAllDecisionsProvision(t *testing.T) {
	c, err := Parse([]byte("provision:\n  clients:\n    a: {token_file: /x/a}\n    b: {token_file: /x/b, read_all_decisions: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cl := c.Provision.Clients; cl["a"].ReadAllDecisions || !cl["b"].ReadAllDecisions {
		t.Errorf("clients: %+v, want the right only with the key", cl)
	}
}
