# CrossMouse

CrossMouse shares one mouse and keyboard between devices on a LAN. Devices are symmetric peers: control moves through an explicit graph of monitor edges, not through a single host/client pair.

## Language

**Peer**:
One device running CrossMouse. Any peer can hold the physical input, inject remote input, or relay a handoff.
_Avoid_: host, client, server, master, slave

**Pairing**:
The setup in which every peer receives the same shared secret and a unique device ID, and learns neighbours through mDNS/DNS-SD.
_Avoid_: IP-only pairing, enrolment, binding

**Shared secret**:
The pre-shared passphrase from which each authenticated connection derives its AES-GCM key.
_Avoid_: password, PIN, token

**Layout**:
The set of monitors on a peer, each with an ID, rectangle, scale and rotation.
_Avoid_: screen map, display plan

**Neighbour**:
A monitor edge that leads to a device ID and monitor ID on another peer.
_Avoid_: peer link, route

**Handoff**:
The transfer of active input from one peer to another when the cursor crosses a configured monitor edge, carrying a token and an ordered path.
_Avoid_: switch, takeover, handover

**Edge**:
The configured border of a monitor at which a handoff triggers.
_Avoid_: boundary, margin

**Panic hotkey**:
The key combination that immediately releases input back to a local device, regardless of cursor position.
_Avoid_: escape key, kill switch

**Held-key cleanup**:
The release of all currently held keys at the moment of handoff, preventing keys from getting stuck on a remote peer.
_Avoid_: key reset, state flush

**Clipboard sync**:
The propagation of plain-text clipboard content along the current handoff path only.
_Avoid_: clipboard sharing, full-mesh clipboard, copy-paste bridge
