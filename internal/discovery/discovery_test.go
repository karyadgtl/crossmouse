package discovery

import "testing"

func TestBuildAndParsePTRQuery(t *testing.T) {
	packet := BuildPTRQuery(ServiceName)
	msg, err := ParseMessage(packet)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Questions) != 1 {
		t.Fatalf("got %d questions, want 1", len(msg.Questions))
	}
	if msg.Questions[0].Name != ServiceName || msg.Questions[0].Type != typePTR {
		t.Fatalf("unexpected question %+v", msg.Questions[0])
	}
}

func TestReadNamePointers(t *testing.T) {
	data := appendName("example.local")
	name, next, err := readName(data, 0)
	if err != nil {
		t.Fatal(err)
	}
	if name != "example.local." || next != len(data) {
		t.Fatalf("name=%q next=%d", name, next)
	}
}
