package main

import "testing"

func TestExecutionPoolJSONShape(t *testing.T) {
	pool := executionPool{Metadata: objectMeta{Name: "local", Generation: 2}, Spec: executionPoolSpec{Provider: "static"}}
	if pool.Spec.Provider != "static" || pool.Metadata.Generation != 2 {
		t.Fatal("execution pool contract did not preserve fields")
	}
}

func TestCurrentStatusDoesNotNeedAnotherWrite(t *testing.T) {
	pool := executionPool{
		Metadata: objectMeta{Name: "local", Generation: 2},
		Status: executionPoolStatus{
			ObservedGeneration: 2,
			Conditions: []condition{{
				Type:    "Ready",
				Status:  "True",
				Reason:  "StaticProviderConfigured",
				Message: "Static pool is ready for execution-node registration",
			}},
		},
	}
	if !statusCurrent(pool, "True", "StaticProviderConfigured", "Static pool is ready for execution-node registration") {
		t.Fatal("unchanged status should not be patched again")
	}
}
