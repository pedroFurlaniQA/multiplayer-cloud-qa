extends Node
## Dedicated server. Hosts many matches in one process, one Room per match.
## Rooms are created by the first valid join token, so the API never has to
## call the server: the server only calls out.

const JOIN_WAIT := 10.0
const LINGER := 5.0

class Room:
	var id: String
	var arena: Arena
	var players := ["", ""]
	var names := ["", ""]
	var peers: Array = [null, null]
	var last_input := [0, 0]
	var state := "waiting"
	var tick := 0
	var clock := 0.0

var host := ENetConnection.new()
var rooms := {}
var closed := {} # match id -> time, so an old token cannot reopen a match
var seats := {} # peer -> [Room, seat]
var budget := {} # peer -> packets left this second
var outbox: Array[Dictionary] = []
var sending := false
var beating := false
var draining := false
var empty_beats := 0
var lateness: Array[float] = []
var last_tick := 0
var second := 0.0

var server_id := Crypto.new().generate_random_bytes(12).hex_encode()
var api := env("API_URL", "http://backend:8080")
var join_key := env("JOIN_KEY", "")
var server_key := env("SERVER_KEY", "")
var addr := env("PUBLIC_ADDR", "127.0.0.1:7777")
var capacity := int(env("CAPACITY", "50"))
var match_seconds := float(env("MATCH_SECONDS", "30"))
var planted := env("FAULT", "")


static func env(k: String, def: String) -> String:
	var v := OS.get_environment(k)
	return v if v != "" else def


func say(event: String, more := {}) -> void:
	more["event"] = event
	print(JSON.stringify(more))


func _ready() -> void:
	if join_key == "" or server_key == "":
		push_error("JOIN_KEY and SERVER_KEY are required")
		get_tree().quit(1)
		return
	Engine.max_fps = 120
	var err := host.create_host_bound("*", 7777, capacity * 2 + 32, 2)
	if err != OK:
		push_error("cannot bind UDP 7777: %s" % error_string(err))
		get_tree().quit(1)
		return
	say("server_started", {"server": server_id, "capacity": capacity, "fault": planted})
	beat()


func _process(_dt: float) -> void:
	# Bounded, so a flood of packets cannot starve the simulation.
	for i in 5000:
		var ev: Array = host.service(0)
		var peer: ENetPacketPeer = ev[1]
		match ev[0]:
			ENetConnection.EVENT_CONNECT:
				peer.set_timeout(0, 4000, 8000)
				budget[peer] = 90
			ENetConnection.EVENT_DISCONNECT:
				leave(peer)
			ENetConnection.EVENT_RECEIVE:
				receive(peer, peer.get_packet())
			_:
				return


func leave(peer: ENetPacketPeer) -> void:
	budget.erase(peer)
	if not seats.has(peer):
		return
	var room: Room = seats[peer][0]
	var seat: int = seats[peer][1]
	seats.erase(peer)
	if room.peers[seat] == peer: # false when a reconnection took the seat
		room.peers[seat] = null
		room.arena.dir[seat] = Vector2.ZERO


func receive(peer: ENetPacketPeer, raw: PackedByteArray) -> void:
	budget[peer] = budget.get(peer, 90) - 1
	if budget[peer] < 0 or raw.size() > 1024:
		return
	var json := JSON.new()
	if json.parse(raw.get_string_from_utf8()) != OK or not json.data is Dictionary:
		return
	var m: Dictionary = json.data
	match m.get("t"):
		"join":
			join(peer, str(m.get("token", "")))
		"in":
			if not seats.has(peer) or not (m.get("x") is float and m.get("y") is float and m.get("n") is float):
				return
			var room: Room = seats[peer][0]
			var seat: int = seats[peer][1]
			if int(m.n) > room.last_input[seat]: # late packets are ignored
				room.last_input[seat] = int(m.n)
				room.arena.steer(seat, m.x, m.y)


func refuse(peer: ENetPacketPeer, why: String) -> void:
	send(peer, {"t": "refused", "why": why}, true)
	peer.peer_disconnect_later()


func join(peer: ENetPacketPeer, token: String) -> void:
	if seats.has(peer):
		return
	var c := JoinToken.verify(token, join_key, Time.get_unix_time_from_system())
	if c.has("error") and planted == "open_door":
		# Planted bug: the payload is read without checking the signature.
		var body: Variant = JSON.parse_string(JoinToken._b64(token.get_slice(".", 0)).get_string_from_utf8())
		if body is Dictionary and body.has("mid"):
			c = body
	if c.has("error"):
		refuse(peer, c.error)
		return
	if closed.has(c.mid):
		refuse(peer, "match_over")
		return
	var room: Room = rooms.get(c.mid)
	if room == null:
		if rooms.size() >= capacity:
			refuse(peer, "server_full")
			return
		room = Room.new()
		room.id = c.mid
		room.arena = Arena.new(c.mid)
		room.arena.trust_client = planted == "speed_hack"
		rooms[c.mid] = room
	if room.state == "over":
		refuse(peer, "match_over")
		return
	var seat := int(c.seat)
	if room.players[seat] != "" and room.players[seat] != c.sub:
		refuse(peer, "seat_taken")
		return
	var old: Variant = room.peers[seat]
	if old != null:
		seats.erase(old)
		old.peer_disconnect_later()
	if room.players[seat] == c.sub and planted == "reconnect_reset":
		room.arena.score[seat] = 0
	room.players[seat] = c.sub
	room.names[seat] = str(c.get("name", "player"))
	room.peers[seat] = peer
	room.last_input[seat] = 0
	seats[peer] = [room, seat]
	send(peer, {"t": "welcome", "seat": seat, "match": room.id, "seconds": match_seconds}, true)
	if room.state == "waiting" and room.players[0] != "" and room.players[1] != "":
		room.state = "playing"
		room.clock = 0.0


func send(peer: Variant, m: Dictionary, reliable := false) -> void:
	if peer != null and peer.get_state() == ENetPacketPeer.STATE_CONNECTED:
		var flag := ENetPacketPeer.FLAG_RELIABLE if reliable else 0
		peer.send(0 if reliable else 1, JSON.stringify(m).to_utf8_buffer(), flag)


func _physics_process(dt: float) -> void:
	var start := Time.get_ticks_usec()
	for id: String in rooms.keys():
		advance(rooms[id], dt)
	host.flush()
	var now := Time.get_ticks_usec()
	if last_tick > 0:
		# How far this tick started from when it was due: the number that
		# grows first when the machine runs out of CPU.
		lateness.append(maxf(0.0, (start - last_tick) / 1000.0 - dt * 1000.0) + (now - start) / 1000.0)
	last_tick = start
	second += dt
	if second >= 1.0:
		second = 0.0
		for p: ENetPacketPeer in budget:
			budget[p] = 90
		for id: String in closed.keys():
			if closed[id] < now - 300_000_000:
				closed.erase(id)
		if not draining and FileAccess.file_exists("/tmp/drain"):
			draining = true
			say("draining", {"matches": rooms.size()})
		beat()
	if draining and empty_beats >= 2 and rooms.is_empty() and outbox.is_empty() and not sending:
		say("drained")
		get_tree().quit(0)


func advance(room: Room, dt: float) -> void:
	room.clock += dt
	match room.state:
		"waiting":
			if room.clock >= JOIN_WAIT:
				finish(room)
		"playing":
			room.arena.step(dt)
			room.tick += 1
			var coins := []
			for c in room.arena.coins:
				coins.append([c.x, c.y])
			var players := []
			for i in 2:
				var p := room.arena.pos[i]
				players.append([snappedf(p.x, 0.1), snappedf(p.y, 0.1), room.arena.score[i]])
			for i in 2:
				send(room.peers[i], {"t": "s", "k": room.tick, "a": room.last_input[i], "p": players, "c": coins,
					"n": room.names, "left": snappedf(match_seconds - room.clock, 0.1)})
			if room.clock >= match_seconds:
				finish(room)
		"over":
			if room.clock >= LINGER:
				for p: Variant in room.peers:
					if p != null:
						p.peer_disconnect_later()
				rooms.erase(room.id)


func finish(room: Room) -> void:
	room.state = "over"
	room.clock = 0.0
	closed[room.id] = Time.get_ticks_usec()
	for p: Variant in room.peers:
		send(p, {"t": "end", "scores": room.arena.score}, true)
	# One score per player who came. A missing one tells the API who did not.
	var scores := {}
	for i in 2:
		if room.players[i] != "":
			scores[room.players[i]] = room.arena.score[i]
	outbox.append({"match_id": room.id, "server_id": server_id, "scores": scores})
	deliver()


func call_api(method: int, path: String, body: Dictionary) -> Array:
	var http := HTTPRequest.new()
	http.timeout = 4.0
	add_child(http)
	var headers := ["Content-Type: application/json", "X-Server-Key: " + server_key]
	var out := [0, {}]
	if http.request(api + path, headers, method, JSON.stringify(body)) == OK:
		var r: Array = await http.request_completed
		if r[0] == HTTPRequest.RESULT_SUCCESS:
			var data: Variant = JSON.parse_string(r[3].get_string_from_utf8())
			out = [r[1], data if data is Dictionary else {}]
	http.queue_free()
	return out


## Results leave in order and stay in the outbox until the API accepts them.
func deliver() -> void:
	if sending:
		return
	sending = true
	while not outbox.is_empty():
		var r: Array = await call_api(HTTPClient.METHOD_POST, "/internal/v1/results", outbox[0])
		if r[0] >= 200 and r[0] < 300:
			outbox.pop_front()
		elif r[0] >= 400 and r[0] < 500:
			say("result_refused", {"status": r[0], "result": outbox.pop_front()})
		else:
			await get_tree().create_timer(0.5).timeout
	sending = false


func beat() -> void:
	if beating:
		return
	beating = true
	lateness.sort()
	var p99 := lateness[int((lateness.size() - 1) * 0.99)] if lateness.size() > 0 else 0.0
	if lateness.size() >= 200:
		lateness.clear()
	var told := draining
	var r: Array = await call_api(HTTPClient.METHOD_PUT, "/internal/v1/servers/" + server_id, {
		"addr": addr, "capacity": capacity, "draining": draining,
		"tick_p99_ms": snappedf(p99, 0.01), "peers": seats.size()})
	# Counts only once the API knows this server takes no new matches, and
	# twice in a row, for a match that was being assigned at that very moment.
	if r[0] == 200 and told:
		empty_beats = empty_beats + 1 if int(r[1].get("active", -1)) == 0 else 0
	beating = false
