package topology

import "testing"

func TestCrossedAndMapCrossing(t *testing.T) {
	m := Monitor{ID: "a", Width: 1920, Height: 1080, Scale: 1}
	point, ok := Crossed(m, EdgeRight, Point{X: 1900, Y: 540}, Point{X: 1921, Y: 540})
	if !ok {
		t.Fatal("right-edge crossing was not detected")
	}
	dst := Monitor{ID: "b", Width: 1280, Height: 720, Scale: 1}
	mapped, err := MapCrossing(m, EdgeRight, point, dst)
	if err != nil {
		t.Fatal(err)
	}
	if mapped.X != 0 {
		t.Fatalf("mapped X = %v, want left edge of destination", mapped.X)
	}
	if mapped.Y < 359 || mapped.Y > 361 {
		t.Fatalf("mapped Y = %v, want about 360", mapped.Y)
	}
}

func TestLayoutValidateNeighbors(t *testing.T) {
	layout := Layout{
		Version:   1,
		Monitors:  []Monitor{{ID: "a", Width: 100, Height: 100, Scale: 1}},
		Neighbors: Map{"a": {EdgeRight: Neighbor{DeviceID: "peer", MonitorID: "p"}}},
	}
	if err := layout.Validate("self"); err != nil {
		t.Fatal(err)
	}
	layout.Neighbors["a"][EdgeLeft] = Neighbor{DeviceID: "self", MonitorID: "a"}
	if err := layout.Validate("self"); err == nil {
		t.Fatal("self neighbour was accepted")
	}
}
