extends Node2D
## The game a person plays: arrows or WASD, Enter to find a match.
## It only draws what the server says and sends the direction being held.

const COLORS := [Color("4cc9f0"), Color("f72585")]

var args := {}
var api := Api.new()
var link: Link
var status := "Press Enter to play"
var shown: Array[Vector2] = [Vector2.ZERO, Vector2.ZERO]
var next_input := 0
var busy := false


func _ready() -> void:
	api.base = args.get("api", "http://127.0.0.1:18080")
	add_child(api)
	if args.has("auto"):
		play()
	if args.has("record"):
		record(args.record)


## "--record DIR" saves ten frames a second, for the picture in the README.
func record(dir: String) -> void:
	for i in 400:
		await get_tree().create_timer(0.1).timeout
		await RenderingServer.frame_post_draw
		get_viewport().get_texture().get_image().save_jpg("%s/%04d.jpg" % [dir, i], 0.9)
		if i > 20 and not busy:
			break
	get_tree().quit()


func play() -> void:
	busy = true
	status = "Connecting..."
	queue_redraw()
	if api.token == "" and not await api.sign_up("player-%03d" % (randi() % 1000)):
		return stop("The API did not answer. Press Enter to try again")
	status = "Looking for an opponent..."
	var t := await api.find_match(120)
	if t.is_empty():
		return stop("Nobody showed up. Press Enter to try again")
	link = Link.new()
	link.open(args.get("addr", t.server), t.join_token)
	status = "Waiting for the other player..."


func stop(text: String) -> void:
	busy = false
	status = text


func _process(dt: float) -> void:
	if not busy and Input.is_action_just_pressed("ui_accept"):
		play()
	if link and busy:
		var fresh := link.snap.is_empty()
		link.poll()
		if not link.snap.is_empty():
			for i in 2:
				var real := Vector2(link.snap.p[i][0], link.snap.p[i][1])
				shown[i] = real if fresh else shown[i].lerp(real, 1.0 - exp(-18.0 * dt))
		if Time.get_ticks_msec() >= next_input:
			next_input = Time.get_ticks_msec() + 50
			link.steer(direction())
		match link.state:
			"over":
				var mine: int = link.final[link.seat]
				var theirs: int = link.final[1 - link.seat]
				var word := "You win" if mine > theirs else ("You lose" if mine < theirs else "Draw")
				stop("%s  %d - %d.  Enter to play again" % [word, mine, theirs])
			"lost":
				stop("Connection lost. Press Enter to play again")
			"refused":
				stop("Refused: %s. Press Enter to play again" % link.why)
	queue_redraw()


func direction() -> Vector2:
	if args.has("auto") and not link.snap.is_empty():
		var me := Vector2(link.snap.p[link.seat][0], link.snap.p[link.seat][1])
		var best := Vector2.INF
		for c: Array in link.snap.c:
			if me.distance_to(Vector2(c[0], c[1])) < me.distance_to(best):
				best = Vector2(c[0], c[1])
		return (best - me).normalized()
	var held := func(a: Key, b: Key) -> float:
		return 1.0 if Input.is_physical_key_pressed(a) or Input.is_physical_key_pressed(b) else 0.0
	return Vector2(held.call(KEY_RIGHT, KEY_D) - held.call(KEY_LEFT, KEY_A),
		held.call(KEY_DOWN, KEY_S) - held.call(KEY_UP, KEY_W)).limit_length(1.0)


func _draw() -> void:
	var font := ThemeDB.fallback_font
	draw_rect(Rect2(0, 0, 960, 60), Color("10131f"))
	if link and not link.snap.is_empty():
		draw_set_transform(Vector2(0, 60))
		for x in range(0, 961, 60):
			draw_line(Vector2(x, 0), Vector2(x, 540), Color(1, 1, 1, 0.03))
		for y in range(0, 541, 60):
			draw_line(Vector2(0, y), Vector2(960, y), Color(1, 1, 1, 0.03))
		for c: Array in link.snap.c:
			draw_circle(Vector2(c[0], c[1]), Arena.COIN_RADIUS, Color("ffd166"))
			draw_circle(Vector2(c[0], c[1]), Arena.COIN_RADIUS * 0.6, Color("f4a300"))
		for i in 2:
			draw_circle(shown[i], Arena.RADIUS, COLORS[i])
			if i == link.seat:
				draw_arc(shown[i], Arena.RADIUS + 5, 0, TAU, 32, Color.WHITE, 2.0)
		draw_set_transform(Vector2.ZERO)
		for i in 2:
			var text := "%s  %d" % [link.snap.n[i], link.snap.p[i][2]]
			if i == link.seat:
				text += "  (you)"
			draw_string(font, Vector2(24 if i == 0 else 560, 38), text,
				HORIZONTAL_ALIGNMENT_LEFT if i == 0 else HORIZONTAL_ALIGNMENT_RIGHT, 376, 22, COLORS[i])
		draw_string(font, Vector2(400, 38), "%0.0f s" % maxf(0, link.snap.left), HORIZONTAL_ALIGNMENT_CENTER, 160, 26)
		draw_string(font, Vector2(12, 590), "ping %d ms" % link.rtt, HORIZONTAL_ALIGNMENT_LEFT, -1, 14, Color(1, 1, 1, 0.5))
	if not busy or link == null or link.snap.is_empty():
		draw_rect(Rect2(0, 270, 960, 80), Color(0, 0, 0, 0.7))
		draw_string(font, Vector2(0, 320), status, HORIZONTAL_ALIGNMENT_CENTER, 960, 28)
