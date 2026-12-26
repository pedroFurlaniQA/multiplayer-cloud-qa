extends Node
## Headless players. Each one uses the same API and the same UDP protocol as a
## person would, and prints one JSON line with what it saw.
##   --bots N        how many
##   --play greedy|idle|cheat|rejoin|leave
##   --token T       skip the API and join with this token
##   --addr H:P      override the address given by the API
##   --ramp S        spread the starts over S seconds

var args := {}
var pending := 0


func _ready() -> void:
	Engine.max_fps = 120
	pending = int(args.bots)
	var ramp := float(args.get("ramp", "0"))
	for i in pending:
		run(i, ramp * i / pending)


func report(d: Dictionary) -> void:
	print("BOT " + JSON.stringify(d))
	pending -= 1
	if pending == 0:
		get_tree().quit()


func run(i: int, wait: float) -> void:
	if wait > 0:
		await get_tree().create_timer(wait).timeout
	var play: String = args.get("play", "greedy")
	var out := {"bot": i, "play": play}
	var api := Api.new()
	api.base = args.get("api", "http://backend:8080")
	add_child(api)
	var token: String = args.get("token", "")
	var addr: String = args.get("addr", "game:7777")
	if token == "":
		if not await api.sign_up("bot-%d" % i):
			out.state = "signup_failed"
			return report(out)
		out.player = api.player
		var began := Time.get_ticks_msec()
		var t := await api.find_match()
		out.wait_ms = Time.get_ticks_msec() - began
		if t.is_empty():
			out.state = "no_match"
			return report(out)
		out.match = t.match_id
		token = t.join_token
	if play == "absent":
		out.state = "absent"
		return report(out)

	var link := Link.new()
	link.open(addr, token)
	var next_input := 0
	var rejoined := false
	while link.state in ["connecting", "playing"]:
		await get_tree().process_frame
		link.poll()
		var now := Time.get_ticks_msec()
		if link.state != "playing" or link.snap.is_empty() or now < next_input:
			continue
		next_input = now + 50
		link.steer(think(play, link))
		if play == "leave" and link.snap.p[link.seat][2] >= 2:
			out.score_before = link.snap.p[link.seat][2]
			link.close()
			out.state = "left"
			return report(out)
		if play == "rejoin" and not rejoined and link.snap.p[link.seat][2] >= 2:
			rejoined = true
			out.score_before = link.snap.p[link.seat][2]
			link.close()
			await get_tree().create_timer(0.5).timeout
			link = Link.new()
			link.open(addr, token)
			while link.snap.is_empty() and link.state in ["connecting", "playing"]:
				await get_tree().process_frame
				link.poll()
			if not link.snap.is_empty():
				out.score_after = link.snap.p[link.seat][2]
	out.merge({"state": link.state, "why": link.why, "seat": link.seat, "scores": link.final,
		"snapshots": link.snapshots, "top_speed": snappedf(link.top_speed, 0.1), "rtt_ms": link.rtt, "reconnects": link.reconnects,
		"gap_p50": Link.pct(link.gaps, 0.5), "gap_p95": Link.pct(link.gaps, 0.95), "gap_max": Link.pct(link.gaps, 1.0),
		"delay_p50": Link.pct(link.delays, 0.5), "delay_p95": Link.pct(link.delays, 0.95)})
	report(out)


func think(play: String, link: Link) -> Vector2:
	if play == "idle":
		return Vector2.ZERO
	var me := Vector2(link.snap.p[link.seat][0], link.snap.p[link.seat][1])
	var best := Vector2.INF
	for c: Array in link.snap.c:
		var p := Vector2(c[0], c[1])
		if me.distance_to(p) < me.distance_to(best):
			best = p
	var v := (best - me).normalized()
	return v * 8.0 if play == "cheat" else v
