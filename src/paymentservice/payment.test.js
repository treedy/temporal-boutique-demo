const test = require('node:test');
const assert = require('node:assert');
const path = require('path');
const grpc = require('@grpc/grpc-js');
const HipsterShopServer = require('./server');

const card = {
  credit_card_number: '4432-8015-6152-0454',
  credit_card_cvv: 672,
  credit_card_expiration_year: new Date().getFullYear() + 2,
  credit_card_expiration_month: 1
};
const amount = { currency_code: 'USD', units: 10, nanos: 0 };

let hs;
let client;
let redisClient;

function createInMemoryRedis () {
  const store = new Map();
  return {
    connect: async () => {},
    get: async (key) => (store.has(key) ? store.get(key) : null),
    set: async (key, val) => { store.set(key, val); },
    quit: async () => {}
  };
}

test.before(async () => {
  hs = new HipsterShopServer(path.join(__dirname, 'proto'), 0);
  if (!process.env.REDIS_ADDR) {
    hs.authorizations.client = createInMemoryRedis();
  }
  redisClient = hs.authorizations.client;
  const port = await new Promise((resolve, reject) =>
    hs.server.bindAsync('127.0.0.1:0', grpc.ServerCredentials.createInsecure(),
      (err, p) => (err ? reject(err) : resolve(p))));
  const Payment = hs.packages.hipsterShop.hipstershop.PaymentService;
  client = new Payment(`127.0.0.1:${port}`, grpc.credentials.createInsecure());
});

test.after(async () => {
  client.close();
  hs.server.forceShutdown();
  if (hs.authorizations.ready) {
    await redisClient.quit();
  }
});

const call = (method, req) => new Promise((resolve, reject) =>
  client[method](req, (err, res) => (err ? reject(err) : resolve(res))));

const rejectsWith = (promise, code) =>
  assert.rejects(promise, (err) => err.code === code);

const seedCard = async (key, cc) => {
  await hs.authorizations.connect();
  await redisClient.set(key, JSON.stringify(cc));
  return key;
};

const authorize = async (key = 'credit_card:test-order-valid', cc = card) => {
  await seedCard(key, cc);
  return (await call('authorize', { amount, credit_card_key: key })).authorization_id;
};

test('charge is unchanged', async () => {
  const res = await call('charge', { amount, credit_card: card });
  assert.ok(res.transaction_id);
});

test('authorize returns an id and rejects invalid cards like charge', async () => {
  assert.ok(await authorize());
  const bad = { ...card, credit_card_number: '1234' };
  const badKey = await seedCard('credit_card:test-order-bad', bad);
  const expected = await call('charge', { amount, credit_card: bad }).catch((e) => e);
  const actual = await call('authorize', { amount, credit_card_key: badKey }).catch((e) => e);
  assert.ok(expected instanceof Error);
  assert.strictEqual(actual.message, expected.message);
});

test('authorize returns NOT_FOUND when credit card key is missing or expired', async () => {
  await rejectsWith(
    call('authorize', { amount, credit_card_key: 'credit_card:does-not-exist' }),
    grpc.status.NOT_FOUND
  );
  await rejectsWith(
    call('authorize', { amount, credit_card_key: '' }),
    grpc.status.NOT_FOUND
  );
});

test('capture is idempotent', async () => {
  const id = await authorize();
  const a = await call('capture', { authorization_id: id });
  const b = await call('capture', { authorization_id: id });
  assert.ok(a.transaction_id);
  assert.strictEqual(a.transaction_id, b.transaction_id);
});

test('void is idempotent', async () => {
  const id = await authorize();
  await call('void', { authorization_id: id });
  await call('void', { authorization_id: id });
});

test('unknown authorization is NOT_FOUND', async () => {
  await rejectsWith(call('capture', { authorization_id: 'nope' }), grpc.status.NOT_FOUND);
  await rejectsWith(call('void', { authorization_id: 'nope' }), grpc.status.NOT_FOUND);
});

test('void after capture and capture after void are FAILED_PRECONDITION', async () => {
  const captured = await authorize();
  await call('capture', { authorization_id: captured });
  await rejectsWith(call('void', { authorization_id: captured }), grpc.status.FAILED_PRECONDITION);

  const voided = await authorize();
  await call('void', { authorization_id: voided });
  await rejectsWith(call('capture', { authorization_id: voided }), grpc.status.FAILED_PRECONDITION);
});
