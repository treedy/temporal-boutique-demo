const grpc = require('@grpc/grpc-js');
const { v4: uuidv4 } = require('uuid');
const { validateCard } = require('./charge');

class AuthorizationStore {
  constructor () {
    this.authorizations = new Map();
  }

  authorize (request) {
    validateCard(request.credit_card);
    const authorizationId = uuidv4();
    this.authorizations.set(authorizationId, { state: 'AUTHORIZED', transactionId: null });
    return { authorization_id: authorizationId };
  }

  capture (request) {
    const auth = this.get(request.authorization_id);
    if (auth.state === 'VOIDED') {
      throw statusError(grpc.status.FAILED_PRECONDITION, 'Authorization has been voided');
    }
    if (auth.state === 'AUTHORIZED') {
      auth.state = 'CAPTURED';
      auth.transactionId = uuidv4();
    }
    return { transaction_id: auth.transactionId };
  }

  void (request) {
    const auth = this.get(request.authorization_id);
    if (auth.state === 'CAPTURED') {
      throw statusError(grpc.status.FAILED_PRECONDITION, 'Authorization has already been captured');
    }
    auth.state = 'VOIDED';
    return {};
  }

  get (id) {
    const auth = this.authorizations.get(id);
    if (!auth) { throw statusError(grpc.status.NOT_FOUND, `Unknown authorization ${id}`); }
    return auth;
  }
}

function statusError (code, message) {
  const err = new Error(message);
  err.code = code;
  return err;
}

module.exports = AuthorizationStore;
