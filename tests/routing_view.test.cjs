const test = require('node:test');
const assert = require('node:assert/strict');
const {samplePresentation, parseBudget} = require('../web/routing-view.js');

test('expired samples are historical and never labelled as current throughput', () => {
  const result = samplePresentation({sample_state: 'stale', sampled_at: '2026-12-03T10:05:08Z', sample_age_seconds: 60000, mbps: 127.6, sample_kind: 'generic'});
  assert.equal(result.badge, '已过期');
  assert.equal(result.title, '历史测速 127.6 Mbps');
  assert.match(result.detail, /不参与当前择优/);
  assert.doesNotMatch(result.title, /当前/);
});

test('fresh X media samples distinguish video throughput from image response', () => {
  const result = samplePresentation({sample_state: 'fresh', sampled_at: '2026-12-04T03:00:00Z', sample_age_seconds: 20, mbps: 80, sample_kind: 'x-media', image_ms: 1250});
  assert.equal(result.badge, '有效样本');
  assert.equal(result.title, 'X 视频样本 80.0 Mbps');
  assert.match(result.detail, /X 图片与视频/);
  assert.equal(result.image, '图片响应 1.25 秒');
});

test('missing and rejected samples do not display a misleading zero speed', () => {
  assert.equal(samplePresentation({}).title, '尚无下载样本');
  const rejected = samplePresentation({sample_state: 'failed', sample_error: '测试素材不可用', mbps: 0});
  assert.equal(rejected.title, '本轮样本不可用');
  assert.equal(rejected.detail, '测试素材不可用');
  assert.doesNotMatch(rejected.title, /0\.0 Mbps/);
});

test('legacy timestamps and future clock errors get safe freshness labels', () => {
  const now = Date.parse('2026-12-04T03:00:00Z');
  assert.equal(samplePresentation({sampled_at: '2026-12-04T01:00:00Z', mbps: 100}, now).status, 'stale');
  assert.equal(samplePresentation({sampled_at: '2026-12-04T03:05:00Z', mbps: 100}, now).status, 'stale');
  assert.equal(samplePresentation({sampled_at: '0001-01-01T00:00:00Z'}, now).status, 'missing');
});

test('budget input uses binary GiB and supports fractional values', () => {
  assert.deepEqual(parseBudget('10', 8 * 1024 ** 2, 10 * 1024 ** 3), {bytes: 10737418240});
  assert.deepEqual(parseBudget('0.25', 8 * 1024 ** 2, 10 * 1024 ** 3), {bytes: 268435456});
});

test('invalid or excessive budgets cannot be submitted', () => {
  for (const raw of ['', '-1', '0', 'Infinity', 'NaN', '1e309', '10.01', '0.0001']) {
    assert.equal(typeof parseBudget(raw, 8 * 1024 ** 2, 10 * 1024 ** 3).error, 'string', raw);
  }
});
