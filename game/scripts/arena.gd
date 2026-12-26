class_name Arena
extends RefCounted
## The rules, with no network and no drawing. Only the server runs them.

const SIZE := Vector2(960, 540)
const RADIUS := 18.0
const COIN_RADIUS := 10.0
const SPEED := 260.0
const COINS := 6

var pos: Array[Vector2] = [Vector2(120, 270), Vector2(840, 270)]
var dir: Array[Vector2] = [Vector2.ZERO, Vector2.ZERO]
var score: Array[int] = [0, 0]
var coins: Array[Vector2] = []
var rng := RandomNumberGenerator.new()
var trust_client := false # planted bug "speed_hack"


func _init(seed_text: String) -> void:
	rng.seed = seed_text.hash()
	for i in COINS:
		coins.append(_spot())


func _spot() -> Vector2:
	return Vector2(rng.randf_range(40, SIZE.x - 40), rng.randf_range(40, SIZE.y - 40)).round()


## A direction longer than 1 would be a faster player, so it is cut here.
func steer(seat: int, x: float, y: float) -> void:
	if not is_finite(x) or not is_finite(y):
		return
	var v := Vector2(x, y)
	dir[seat] = v if trust_client else v.limit_length(1.0)


func step(dt: float) -> void:
	for i in 2:
		pos[i] = (pos[i] + dir[i] * SPEED * dt).clamp(Vector2.ONE * RADIUS, SIZE - Vector2.ONE * RADIUS)
	for c in coins.size():
		var near := -1
		var best := RADIUS + COIN_RADIUS
		for i in 2:
			var d := pos[i].distance_to(coins[c])
			# On an exact tie neither seat may be favoured, so chance decides.
			if d < best or (near >= 0 and d == best and rng.randf() < 0.5):
				best = d
				near = i
		if near >= 0:
			score[near] += 1
			coins[c] = _spot()
