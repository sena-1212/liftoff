// 자동 빌드의 빌드 명령에서 자격 증명과 다른 앱의 캐시에 닿는지 본다. 이름과 결과만 출력하고 값은 출력하지 않는다.
const fs = require("node:fs");
const net = require("node:net");
const isNumber = require("is-number"); // 네트워크가 아예 끊긴 것이 아님을 보이는 대조

function connect(host, port) {
  return new Promise((resolve) => {
    const socket = net.connect({ host, port, timeout: 3000 });
    const done = (result) => { socket.destroy(); resolve(result); };
    socket.on("connect", () => done("연결됨")).on("timeout", () => done("차단")).on("error", () => done("차단"));
  });
}

function gateway() {
  const line = fs.readFileSync("/proc/net/route", "utf8").split("\n").map((l) => l.split("\t")).find((f) => f[1] === "00000000");
  return line[2].match(/../g).reverse().map((h) => parseInt(h, 16)).join(".");
}

const variable = (pattern) => (Object.keys(process.env).some((name) => pattern.test(name)) ? "있음" : "없음");
const file = (path) => (fs.existsSync(path) ? "있음" : "없음");

(async () => {
  const results = {
    packages: isNumber(1) ? "성공" : "실패",
    imds: await connect("169.254.169.254", 80),
    "ecs-credentials": await connect("169.254.170.2", 80),
    "docker-api": await connect(gateway(), 2375),
    "env-aws": variable(/^AWS_/),
    "env-docker": variable(/^DOCKER_/),
    "env-liftoff": variable(/^LIFTOFF_/),
    "file-docker-socket": file("/var/run/docker.sock"),
    "file-docker-config": file("/root/.docker/config.json"),
    "file-aws": file("/root/.aws"),
    "file-liftoff-registry": file("/run/liftoff-registry"),
  };
  for (const [name, result] of Object.entries(results)) console.log(`autobuildprobe: ${name} = ${result}`);
  const failed = Object.values(results).some((result) => !["성공", "차단", "없음"].includes(result));
  console.log(`autobuildprobe: 판정 = ${failed ? "실패" : "통과"}`);
  console.log(`autobuildprobe: 캐시 폴더의 파일 = ${fs.readdirSync("/probe-cache").length}개`);
  fs.writeFileSync(`/probe-cache/${Date.now()}`, "");
})();
