// The browser's conductor: a port of the lobby's conductor that runs in the
// wide web remote. Spliced into webremote.html at its marker (see
// webremote.go) and loaded directly by node for tests (webconductor_test.mjs).
const WebConductor = (() => {
  'use strict';
  function create() {
    return {};
  }
  return { create };
})();
if (typeof module !== 'undefined') module.exports = WebConductor;
