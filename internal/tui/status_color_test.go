package tui

import "testing"

func TestAcceptedFlagAndRunningWriteupUseDistinctColors(t *testing.T) {
	item := topic{TaskState: "complete", FlagStatus: "ACCEPTED", Writeup: "running"}
	parts := stage(item)
	if len(parts) != 2 {
		t.Fatalf("stage parts=%+v", parts)
	}
	if parts[0].text != "Flag 已通过" || parts[0].color != green {
		t.Fatalf("accepted flag part=%+v, want green", parts[0])
	}
	if parts[1].text != "   WP 撰写中" || parts[1].color != gold {
		t.Fatalf("running writeup part=%+v, want yellow", parts[1])
	}
	if _, color := flagState(item); color != green {
		t.Fatalf("accepted flag color=%v, want green", color)
	}
	if _, color := reportState(item); color != gold {
		t.Fatalf("running writeup color=%v, want yellow", color)
	}
}

func TestWaitingEnvironmentHasDedicatedState(t *testing.T) {
	label, color := state("waiting_environment")
	if label != "等待环境" || color != gold {
		t.Fatalf("waiting environment state=%q color=%v", label, color)
	}
	parts := stage(topic{TaskState: "waiting_environment"})
	if len(parts) != 1 || parts[0].text != "等待环境" || parts[0].color != gold {
		t.Fatalf("waiting environment stage=%+v", parts)
	}
}
