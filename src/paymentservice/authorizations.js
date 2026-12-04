const grpc = require('@grpc/grpc-js');
const { createClient } = require('redis');
const { v4: uuidv4 } = require('uuid');
const { validateCard } = require('./charge');

class AuthorizationStore {
  constructor () {
    this.client = createClient({ url: `redis://${process.env.REDIS_ADDR}` });
    this.client.on('error', (err) => console.warn('Redis client error', err));
    this.ready = null;
  }

  connect () {
    if (!this.ready) { this.ready = this.client.connect(); }
    return this.ready;
  }

  async save (id, auth) {
    await this.connect();
    await this.client.set(`authorization:${id}`, JSON.stringify(auth));
  }

  async authorize (request) {
    const cc = await this.getCreditCard(request.credit_card_key);
    validateCard(cc);
    // const authorizationId = uuidv4();
    // Authorization ID *should* come from an idempotent service/Activity.
    // Would be better if we also passed in the order ID
    const authorizationId = `${cc.credit_card_number}${request.amount.units}#UNIQUE-KEY`;
    await this.save(authorizationId, { state: 'AUTHORIZED', transactionId: null });
    // For live testing purposes
    const magicCCNum = '4242424242424242';
    console.log(request)
    if (cc.credit_card_number === magicCCNum && process.env.TEST_BREAK === '1') {
      console.log('Sleeping for 5 minutes');
      this.block(5*60*1000);
    } else {
      console.log('Did not find magicCCNum or TEST_BREAK', cc.credit_card_number, process.env.TEST_BREAK);
    }

    return { authorization_id: authorizationId };
  }

  block(ms) {
    const sab = new SharedArrayBuffer(4);
    const int32 = new Int32Array(sab);
    Atomics.wait(int32, 0, 0, ms);
  }

  async capture (request) {
    const auth = await this.get(request.authorization_id);
    if (auth.state === 'VOIDED') {
      throw statusError(grpc.status.FAILED_PRECONDITION, 'Authorization has been voided');
    }
    if (auth.state === 'AUTHORIZED') {
      auth.state = 'CAPTURED';
      auth.transactionId = uuidv4();
      await this.save(request.authorization_id, auth);
    }
    return { transaction_id: auth.transactionId };
  }

  async void (request) {
    const auth = await this.get(request.authorization_id);
    if (auth.state === 'CAPTURED') {
      throw statusError(grpc.status.FAILED_PRECONDITION, 'Authorization has already been captured');
    }
    auth.state = 'VOIDED';
    await this.save(request.authorization_id, auth);
    return {};
  }

  async getCreditCard (key) {
    if (!key) { throw statusError(grpc.status.NOT_FOUND, 'Missing credit card key'); }
    await this.connect();
    const raw = await this.client.get(key);
    if (!raw) { throw statusError(grpc.status.NOT_FOUND, `Credit card not found for key ${key}`); }
    return JSON.parse(raw);
  }

  async get (id) {
    await this.connect();
    const raw = await this.client.get(`authorization:${id}`);
    if (!raw) { throw statusError(grpc.status.NOT_FOUND, `Unknown authorization ${id}`); }
    return JSON.parse(raw);
  }
}

function statusError (code, message) {
  const err = new Error(message);
  err.code = code;
  return err;
}

module.exports = AuthorizationStore;
