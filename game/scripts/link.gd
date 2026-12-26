class_name Link
extends RefCounted
## UDP connection of one player to the game server, with the measurements
## that say how the match felt from this side of the network.

signal message(m: Dictionary)

var state := "connecting"
var why := ""
var seat := -1
var snap := {}
var final: Array = []
var snapshots := 0
var gaps: Array[float] = []
var delays: Array[float] = []
var top_speed := 0.0
var rtt := 0.0
var reconnects := 0

var _host := ENetConnection.new()
var _peer: ENetPacketPeer
var _token := ""
var _addr := ""
var _seq := 0
var _sent := {}
var _last := 0


func open(addr: String, token: String) -> void:
	_token = token
	_addr = addr
	_host.create_host(1, 2)
	var ip := addr.get_slice(":", 0)
	if not ip.is_valid_ip_address():
		ip = IP.resolve_hostname(ip, IP.TYPE_IPV4)
	_peer = _host.connect_to_host(ip, int(addr.get_slice(":", 1)), 2)


func close() -> void:
	if _peer:
		_peer.peer_disconnect_now()
		_host.flush()
	state = "closed"


func steer(v: Vector2) -> void:
	if state != "playing":
		return
	_seq += 1
	_sent[_seq] = Time.get_ticks_usec()
	_send({"t": "in", "x": v.x, "y": v.y, "n": _seq}, 0)


func _send(m: Dictionary, flag: int) -> void:
	_peer.send(1 if flag == 0 else 0, JSON.stringify(m).to_utf8_buffer(), flag)


func poll() -> void:
	while state != "closed":
		var ev: Array = _host.service(0)
		match ev[0]:
			ENetConnection.EVENT_CONNECT:
				_peer.set_timeout(0, 6000, 10000)
				_send({"t": "join", "token": _token}, ENetPacketPeer.FLAG_RELIABLE)
			ENetConnection.EVENT_DISCONNECT:
				if state == "playing" and reconnects == 0:
					# The server keeps the seat, so one more try is worth it.
					reconnects += 1
					state = "connecting"
					_host.destroy()
					_host = ENetConnection.new()
					open(_addr, _token)
				elif state not in ["over", "refused"]:
					state = "lost"
				return
			ENetConnection.EVENT_RECEIVE:
				var m: Variant = JSON.parse_string(_peer.get_packet().get_string_from_utf8())
				if m is Dictionary:
					_read(m)
			_:
				return


func _read(m: Dictionary) -> void:
	match m.get("t"):
		"welcome":
			seat = int(m.seat)
			state = "playing"
		"refused":
			state = "refused"
			why = m.why
		"end":
			state = "over"
			final = m.scores
		"s":
			var now := Time.get_ticks_usec()
			if _last > 0:
				gaps.append((now - _last) / 1000.0)
			_last = now
			var ack := int(m.a)
			if _sent.has(ack):
				delays.append((now - _sent[ack]) / 1000.0)
			for n: int in _sent.keys():
				if n <= ack:
					_sent.erase(n)
			if snap:
				var ticks: float = m.k - snap.k
				for i in 2:
					var a := Vector2(snap.p[i][0], snap.p[i][1])
					top_speed = maxf(top_speed, a.distance_to(Vector2(m.p[i][0], m.p[i][1])) * 20.0 / ticks)
			snap = m
			snapshots += 1
			rtt = _peer.get_statistic(ENetPacketPeer.PEER_ROUND_TRIP_TIME)
	message.emit(m)


static func pct(values: Array[float], q: float) -> float:
	if values.is_empty():
		return -1.0
	var v := values.duplicate()
	v.sort()
	return snappedf(v[int((v.size() - 1) * q)], 0.1)
