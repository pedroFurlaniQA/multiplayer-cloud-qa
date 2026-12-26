// Each virtual user lives the life of a player: sign up, queue, get a match,
// and then the match result comes in, reported the way a game server does.
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Trend, Counter } from 'k6/metrics';

const API = 'http://api:8080';
const JSON_HEADERS = { 'Content-Type': 'application/json' };
const matchWait = new Trend('match_wait', true);
const wins = new Counter('results_reported');

// Alone and with no contention, DynamoDB Local stops at about 180 transactions
// per second. More players than this would measure the emulator, not the API.
const PEAK = Number(__ENV.PEAK || 30);

export const options = {
  stages: [
    { duration: '10s', target: PEAK },
    { duration: '35s', target: PEAK },
    { duration: '5s', target: 0 },
  ],
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<300'],
    // One line per route in the report, to see which one is slow.
    'http_req_duration{name:/v1/players}': ['p(95)<300'],
    'http_req_duration{name:/v1/tokens}': ['p(95)<300'],
    'http_req_duration{name:/v1/queue}': ['p(95)<300'],
    'http_req_duration{name:/internal/v1/results}': ['p(95)<300'],
    'http_req_duration{name:/v1/leaderboard}': ['p(95)<300'],
    'http_req_duration{name:ticket}': ['p(95)<300'],
    'http_req_duration{name:match}': ['p(95)<300'],
    match_wait: ['p(95)<5000'],
    checks: ['rate>0.99'],
  },
};

const post = (path, body, headers = {}) =>
  http.post(API + path, JSON.stringify(body), { headers: { ...JSON_HEADERS, ...headers }, tags: { name: path } });

export default function () {
  const account = post('/v1/players', { name: `k6-${__VU}-${__ITER}`.slice(0, 16) });
  if (!check(account, { 'signed up': (r) => r.status === 201 })) return;
  const login = post('/v1/tokens', account.json());
  if (!check(login, { 'logged in': (r) => r.status === 200 })) return;
  const auth = { Authorization: `Bearer ${login.json('access_token')}` };
  const me = account.json('player_id');

  const start = Date.now();
  let ticket = post('/v1/queue', {}, auth);
  while (ticket.json('status') === 'waiting' && Date.now() - start < 15000) {
    sleep(0.4 + Math.random() * 0.2);
    ticket = http.get(`${API}/v1/tickets/${ticket.json('ticket_id')}`, { headers: auth, tags: { name: 'ticket' } });
  }
  if (!check(ticket, { matched: (r) => r.json('status') === 'matched' })) return;
  matchWait.add(Date.now() - start);

  const match = http.get(`${API}/v1/matches/${ticket.json('match_id')}`, { headers: auth, tags: { name: 'match' } });
  check(match, { 'in my own match': (r) => r.json('players').includes(me) });
  if (ticket.json('seat') === 0) {
    const [a, b] = match.json('players');
    const done = post('/internal/v1/results',
      { match_id: match.json('match_id'), server_id: match.json('server_id'), scores: { [a]: 2, [b]: 1 } },
      { 'X-Server-Key': 'local-only-server-key' });
    check(done, { 'result queued': (r) => r.status === 202 });
    wins.add(1);
  }
  http.get(`${API}/v1/leaderboard`, { tags: { name: '/v1/leaderboard' } });
}
