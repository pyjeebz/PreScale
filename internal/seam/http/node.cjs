// PreScale loads this into Node apps before their own code runs.
//
// Node's HTTP clients follow the proxy settings only while they use Node's shared agent.
// Libraries that bring their own, such as Stripe's, would call the real service during a
// replay. So this sends those connections to PreScale too, at the two places where they
// are opened. Databases, incoming requests and everything else are left alone.
'use strict';
(() => {
  const port = Number(process.env.PRESCALE_DIRECT_PORT);
  let proxy;
  try { proxy = new URL(process.env.HTTP_PROXY); } catch { return; }
  if (!port) return;
  const net = require('net'), tls = require('tls');

  const isProxy = (host, p) => host === proxy.hostname && String(p) === proxy.port;
  const redirect = (options, secure) => {
    const out = { ...options, host: '127.0.0.1', port, lookup: undefined, localAddress: undefined, family: undefined };
    // Ask for the certificate of the service that was meant.
    if (secure && !out.servername && !net.isIP(options.host)) out.servername = options.host;
    return out;
  };

  // http and https: every agent opens its connections here.
  for (const [name, secure] of [['http', false], ['https', true]]) {
    const agent = require(name).Agent.prototype;
    const original = agent.createConnection;
    agent.createConnection = function (options, ...rest) {
      const direct = options && options.host && !options.socketPath && !isProxy(options.host, options.port) &&
        !(this && this.options && this.options.proxyEnv); // Node itself takes that to the proxy
      return original.call(this, direct ? redirect(options, secure) : options, ...rest);
    };
  }

  // undici, which is also behind fetch: it says when it is about to open a connection,
  // and then does so with net.connect or tls.connect before anything else can run.
  let next;
  try {
    require('diagnostics_channel').channel('undici:client:beforeConnect').subscribe(({ connectParams: c }) => {
      next = c && !isProxy(c.hostname, c.port) ? c : undefined;
    });
  } catch { return; } // a Node too old for undici
  for (const [lib, secure] of [[net, false], [tls, true]]) {
    const original = lib.connect;
    lib.connect = function (options, ...rest) {
      const meant = next;
      next = undefined;
      const direct = meant && options && options.host === meant.hostname && !options.socket && !options.path;
      return original.call(this, direct ? redirect(options, secure) : options, ...rest);
    };
  }
  const { syncBuiltinESMExports } = require('module');
  if (syncBuiltinESMExports) syncBuiltinESMExports();
})();
