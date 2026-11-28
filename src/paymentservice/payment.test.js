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

test.before(async () => {
  hs = new HipsterShopServer(path.join(__dirname, 'proto'), 0);
  const port = await new Promise((resolve, reject) =>
    hs.server.bindAsync('127.0.0.1:0', grpc.ServerCredentials.createInsecure(),
      (err, p) => (err ? reject(err) : resolve(p))));
  const Payment = hs.packages.hipsterShop.hipstershop.PaymentService;
  client = new Payment(`127.0.0.1:${port}`, grpc.credentials.createInsecure());
});

test.after(() => {
  client.close();
  hs.server.forceShutdown();
});

const call = (method, req) => new Promise((resolve, reject) =>
  client[method](req, (err, res) => (err ? reject(err) : resolve(res))));

const rejectsWith = (promise, code) =>
  assert.rejects(promise, (err) => err.code === code);

const authorize = async () =>
  (await call('authorize', { amount, credit_card: card })).authorization_id;

test('charge is unchanged', async () => {
  const res = await call('charge', { amount, credit_card: card });
  assert.ok(res.transaction_id);
});

test('authorize returns an id and rejects invalid cards like charge', async () => {
  assert.ok(await authorize());
  const bad = { ...card, credit_card_number: '1234' };
  const expected = await call('charge', { amount, credit_card: bad }).catch((e) => e);
  const actual = await call('authorize', { amount, credit_card: bad }).catch((e) => e);
  assert.ok(expected instanceof Error);
  assert.strictEqual(actual.message, expected.message);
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
