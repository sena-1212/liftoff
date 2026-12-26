require("node:http").createServer((_req, res) => res.end("ok")).listen(process.env.PORT || 3000, "0.0.0.0");
