//go:build e2e

package e2e

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const bootModule = `
package com.example.server;

@org.springframework.web.bind.annotation.RestController
@org.springframework.boot.autoconfigure.SpringBootApplication
public class Application {
	public static void main(String[] args) {
		org.springframework.boot.SpringApplication.run(Application.class, args);
	}

	@org.springframework.web.bind.annotation.GetMapping("/")
	String index() {
		return com.example.core.Greeting.text() + " on Java " + Runtime.version().feature();
	}
}
`

const greeting = `package com.example.core;

public class Greeting {
	public static String text() {
		return "hello from modules";
	}
}
`

// plainServer는 JDK만 쓰는 앱이다. 이름을 바꿔 한 저장소에 여러 앱을 둔다.
const plainServer = `
import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;

public class Main {
	public static void main(String[] args) throws Exception {
		HttpServer server = HttpServer.create(new InetSocketAddress(Integer.parseInt(System.getenv("PORT"))), 0);
		server.createContext("/", exchange -> {
			byte[] body = ("hello from NAME on Java " + System.getProperty("java.version") + " of " + System.getProperty("java.vendor")).getBytes();
			exchange.sendResponseHeaders(200, body.length);
			exchange.getResponseBody().write(body);
			exchange.close();
		});
		server.start();
	}
}
`

func pom(artifact, body string) string {
	return `<project xmlns="http://maven.apache.org/POM/4.0.0"><modelVersion>4.0.0</modelVersion>` + body +
		`<artifactId>` + artifact + `</artifactId></project>`
}

const (
	springParent = `<parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>4.2.1</version><relativePath/></parent>`
	demoParent   = `<parent><groupId>com.example</groupId><artifactId>demo</artifactId><version>1</version><relativePath>../../pom.xml</relativePath></parent>`
	plainGradle  = "plugins { java }\ntasks.jar { manifest { attributes(\"Main-Class\" to \"Main\") } }\n"
	foojay       = "plugins { id(\"org.gradle.toolchains.foojay-resolver-convention\") version \"1.0.0\" }\n"
)

func toolchain(version string) string {
	return "java { toolchain { languageVersion = JavaLanguageVersion.of(" + version + ") } }\n"
}

// 기준 1·6: 모듈이 여러 개인 Maven·Gradle 프로젝트는 실행할 수 있는 JAR를 찾아 뜨고, 다른 것은 시작 명령으로 고른다.
// Gradle은 프로젝트가 요구하는 JDK에서 돌 수 없어도 빌드되고, 앱은 요구한 JDK와 배포사로 뜬다. 빌드 도구가 답하지 않아도 빌드된다.
func TestAutoBuildJavaProjects(t *testing.T) {
	if !allLanguages() {
		t.Skip("set LIFTOFF_E2E_ALL_LANGUAGES=1")
	}
	mavenModules := map[string]string{
		"pom.xml": pom("demo", springParent+`<groupId>com.example</groupId><version>1</version><packaging>pom</packaging>
			<modules><module>libs/core</module><module>services/server</module></modules>`),
		"libs/core/pom.xml": pom("core", demoParent),
		"libs/core/src/main/java/com/example/core/Greeting.java": greeting,
		"services/server/pom.xml": pom("server", demoParent+`<dependencies>
			<dependency><groupId>com.example</groupId><artifactId>core</artifactId><version>1</version></dependency>
			<dependency><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-webmvc</artifactId></dependency></dependencies>
			<build><plugins><plugin><groupId>org.springframework.boot</groupId><artifactId>spring-boot-maven-plugin</artifactId></plugin></plugins></build>`),
		"services/server/src/main/java/com/example/server/Application.java": bootModule,
	}
	gradleModules := map[string]string{
		"settings.gradle.kts": `rootProject.name = "demo"` + "\n" + `include("core", "services:server")`,
		"build.gradle.kts":    "allprojects {\n apply(plugin = \"java\")\n repositories { mavenCentral() }\n}\n",
		"core/src/main/java/com/example/core/Greeting.java": greeting,
		"services/server/build.gradle.kts": `plugins { id("org.springframework.boot") version "4.2.1" }
dependencies {
	implementation(platform("org.springframework.boot:spring-boot-dependencies:4.2.1"))
	implementation("org.springframework.boot:spring-boot-starter-webmvc")
	implementation(project(":core"))
}
`,
		"services/server/src/main/java/com/example/server/Application.java": bootModule,
	}
	twoApps := map[string]string{
		"settings.gradle.kts":           `include("alpha", "beta")`,
		"alpha/build.gradle.kts":        plainGradle,
		"alpha/src/main/java/Main.java": strings.ReplaceAll(plainServer, "NAME", "alpha"),
		"beta/build.gradle.kts":         plainGradle,
		"beta/src/main/java/Main.java":  strings.ReplaceAll(plainServer, "NAME", "beta"),
	}
	single := func(gradle, jdk, settings string) map[string]string {
		files := map[string]string{"settings.gradle.kts": settings + `rootProject.name = "demo"`, "build.gradle.kts": plainGradle,
			"src/main/java/Main.java": plainServer}
		if jdk != "" {
			files["build.gradle.kts"] += toolchain(jdk)
		}
		if gradle != "" {
			files["gradle/wrapper/gradle-wrapper.properties"] = "distributionBase=GRADLE_USER_HOME\ndistributionPath=wrapper/dists\n" +
				"distributionUrl=https\\://services.gradle.org/distributions/gradle-" + gradle + "-bin.zip\nzipStoreBase=GRADLE_USER_HOME\nzipStorePath=wrapper/dists\n"
		}
		return files
	}
	quarkus := map[string]string{
		"pom.xml": pom("demo", `<groupId>com.example</groupId><version>1</version><properties><maven.compiler.release>21</maven.compiler.release></properties>
			<dependencyManagement><dependencies><dependency><groupId>io.quarkus.platform</groupId><artifactId>quarkus-bom</artifactId><version>3.40.2.1</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>
			<dependencies><dependency><groupId>io.quarkus</groupId><artifactId>quarkus-rest</artifactId></dependency></dependencies>
			<build><plugins><plugin><groupId>io.quarkus.platform</groupId><artifactId>quarkus-maven-plugin</artifactId><version>3.40.2.1</version><extensions>true</extensions>
				<executions><execution><goals><goal>build</goal></goals></execution></executions></plugin></plugins></build>`),
		"src/main/resources/application.properties": "quarkus.http.host=0.0.0.0\nquarkus.http.port=${PORT}\n",
		"src/main/java/com/example/Hello.java":      "package com.example;\n\n@jakarta.ws.rs.Path(\"/\")\npublic class Hello {\n\t@jakarta.ws.rs.GET\n\tpublic String hello() {\n\t\treturn \"hello from quarkus\";\n\t}\n}\n",
	}
	groovy := func(gradle, more string) map[string]string {
		files := single(gradle, "", "")
		delete(files, "build.gradle.kts")
		files["build.gradle"] = "plugins { id 'java' }\njar { manifest { attributes('Main-Class': 'Main') } }\n" + more
		return files
	}
	withBuild := func(more string) map[string]string {
		files := single("", "", "")
		files["build.gradle.kts"] += more
		return files
	}
	catalog := single("", "libs.versions.java.get()", foojay)
	catalog["gradle/libs.versions.toml"] = "[versions]\njava = \"25\"\n"
	plainMaven := func(properties string) map[string]string {
		return map[string]string{"src/main/java/Main.java": plainServer,
			"pom.xml": pom("demo", `<groupId>com.example</groupId><version>1</version><properties>`+properties+`</properties><build><plugins><plugin>
				<artifactId>maven-jar-plugin</artifactId><version>3.4.2</version><configuration><archive><manifest><mainClass>Main</mainClass></manifest></archive></configuration></plugin></plugins></build>`)}
	}
	s := newSystem(t, systemOptions{deployTimeout: "60s", maxBuilds: "3"})
	slots := make(buildSlots, 3)
	for name, c := range map[string]struct {
		wrapper   string // 래퍼를 가져올 예제
		files     map[string]string
		body, log string
	}{
		"Maven modules":                     {"java", mavenModules, "hello from modules on Java 21", "Start JAR: services/server/target/server-1.jar"},
		"Gradle modules with a root JAR":    {"kotlin", gradleModules, "hello from modules on Java 21", "Start JAR: services/server/build/libs/server.jar"},
		"Quarkus":                           {"java", quarkus, "hello from quarkus", "Start JAR: target/quarkus-app/quarkus-run.jar"},
		"Maven source and target":           {"java", plainMaven("<maven.compiler.source>25</maven.compiler.source><maven.compiler.target>25</maven.compiler.target>"), "on Java 25", "Runtime JDK: 25"},
		"Maven property reference":          {"java", plainMaven("<jdk>25</jdk><maven.compiler.release>${jdk}</maven.compiler.release>"), "on Java 25", "Runtime JDK: 25"},
		"old Maven target":                  {"java", plainMaven("<maven.compiler.source>1.8</maven.compiler.source><maven.compiler.target>1.8</maven.compiler.target>"), "on Java 21", ""},
		"Gradle version catalog and foojay": {"kotlin", catalog, "on Java 25", "Runtime JDK: 25"},
		"minimum newer than the default":    {"kotlin", withBuild("java { sourceCompatibility = JavaVersion.VERSION_25 }\n"), "on Java 25", ""},
		"JDK file older than the toolchain": {"kotlin", with(single("", "25", ""), ".java-version", "21\n"), "on Java 25", ""},
		"exact JDK of a vendor":             {"kotlin", with(single("", "", ""), ".sdkmanrc", "java=17.0.9-tem\n"), "on Java 17.0.9 of Eclipse Adoptium", "Runtime JDK: 17.0.9+9"},
		"JDK file of a vendor":              {"java", with(plainMaven("<maven.compiler.release>17</maven.compiler.release>"), ".java-version", "corretto-17\n"), "of Amazon.com Inc.", "Runtime JDK: 17"},
		"toolchain of a vendor":             {"kotlin", withBuild("java { toolchain { languageVersion = JavaLanguageVersion.of(17); vendor = JvmVendorSpec.AMAZON } }\n"), "of Amazon.com Inc.", "Runtime JDK: 17"},
		"Gradle that does not answer":       {"kotlin", withBuild("if (\"help\" in gradle.startParameter.taskNames) throw GradleException(\"no\")\n"), "on Java 21", "Could not ask Gradle"},
		"first of two apps":                 {"kotlin", twoApps, "hello from alpha", "beta/build/libs/beta.jar"},
		"the other app":                     {"kotlin", with(twoApps, "Procfile", "web: java -jar beta/build/libs/beta.jar\n"), "hello from beta", ""},
		"toolchain older than Gradle runs":  {"kotlin", single("", "11", ""), "on Java 11", ""},
		"the same with foojay":              {"kotlin", single("", "11", foojay), "on Java 11", ""},
		"toolchain newer than Gradle runs":  {"kotlin", single("8.14.3", "25", ""), "on Java 25", ""},
		"release newer than Gradle's table": {"kotlin", groovy("8.4", "compileJava { options.release = 21 }\n"), "on Java 21", "Runtime JDK: 21"},
		"JDK file newer than Gradle runs":   {"kotlin", with(groovy("9.1.0", ""), ".java-version", "26\n"), "on Java 26", "Runtime JDK: 26"},
		"old Gradle":                        {"kotlin", single("7.6.4", "", ""), "on Java 17", ""},
		"older Gradle":                      {"kotlin", single("6.9.4", "", ""), "on Java 11", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer slots.take()()
			s := s.forSubtest(t)
			repo := newRepo(t)
			repo.copyExample(c.wrapper)
			for _, left := range []string{"src", "build.gradle.kts"} {
				if err := os.RemoveAll(filepath.Join(repo.dir, left)); err != nil {
					t.Fatal(err)
				}
			}
			for file, content := range c.files {
				repo.write(file, content)
			}
			sha := repo.commit("app")
			app := s.registerApp(repo, appPort, "/")
			id := s.push(repo, sha)
			s.autoBuilt(app, id)
			s.wantPage(app, "/", c.body)
			s.wantNoHistory(app, id)
			log := s.buildLog(id)
			if !strings.Contains(log, c.log) {
				t.Errorf("the build log does not show %q:\n%s", c.log, lastLines(log, 40))
			}
			s.wantLanguages(app, id, log, "java")
			switch name {
			case "Maven modules", "Maven source and target", "minimum newer than the default", "old Gradle":
				s.wantNoTools(app, id, "javac")
			}
			if name != "old Gradle" {
				return
			}
			_, first := s.page(app, "/")
			repo.write("README.md", "no change to the app\n")
			again := s.push(repo, repo.commit("readme"))
			s.autoBuilt(app, again)
			s.wantPage(app, "/", first) // 요구 8: 다음 배포도 같은 JDK로 뜬다.
			s.wantLanguages(app, again, s.buildLog(again), "java")
		})
	}
}

// 기준 1: JDK를 적는 흔한 표기를 Gradle이 풀어 답한다. 모듈마다 다른 버전을 적어 어느 표기가 빠졌는지 보인다.
func TestAutoBuildGradleAnswers(t *testing.T) {
	if !allLanguages() {
		t.Skip("set LIFTOFF_E2E_ALL_LANGUAGES=1")
	}
	repo := newRepo(t)
	repo.copyExample("kotlin")
	const kotlin = "plugins { kotlin(\"jvm\") }\n"
	files := map[string]string{
		"settings.gradle.kts":                                  `include("constant", "string", "number", "converted", "release", "lazy", "target", "ktoolchain", "convention", "catalog", "property", "tests")`,
		"build.gradle.kts":                                     "plugins { kotlin(\"jvm\") version \"2.4.21\" apply false }\n",
		"gradle.properties":                                    "jdk=15\n",
		"gradle/libs.versions.toml":                            "[versions]\njdk = \"16\"\n",
		"constant/build.gradle":                                "plugins { id 'java' }\njava { sourceCompatibility = JavaVersion.VERSION_1_8; targetCompatibility = JavaVersion.VERSION_1_8 }\n",
		"string/build.gradle":                                  "plugins { id 'java' }\njava { sourceCompatibility = '25' }\n",
		"number/build.gradle":                                  "plugins { id 'java' }\njava { targetCompatibility = 24 }\n",
		"converted/build.gradle.kts":                           "plugins { java }\njava { sourceCompatibility = JavaVersion.toVersion(\"23\") }\n",
		"release/build.gradle":                                 "plugins { id 'java' }\ntasks.withType(JavaCompile) { options.release = 22 }\n",
		"lazy/build.gradle.kts":                                "plugins { java }\ntasks.compileJava { options.release.set(20) }\n",
		"target/build.gradle.kts":                              kotlin + "kotlin { compilerOptions { jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_19) } }\n",
		"ktoolchain/build.gradle.kts":                          kotlin + "kotlin { jvmToolchain(17) }\n",
		"buildSrc/build.gradle.kts":                            "plugins { `kotlin-dsl` }\nrepositories { gradlePluginPortal() }\n",
		"buildSrc/src/main/kotlin/java-conventions.gradle.kts": "plugins { java }\n" + toolchain("11"),
		"convention/build.gradle.kts":                          "plugins { id(\"java-conventions\") }\n",
		"catalog/build.gradle.kts":                             "plugins { java }\n" + toolchain("libs.versions.jdk.get()"),
		"property/build.gradle.kts":                            "plugins { java }\n" + toolchain("property(\"jdk\").toString()"),
		"tests/build.gradle.kts":                               "plugins { java }\ntasks.compileTestJava { options.release = 14 }\n",
	}
	for file, content := range files {
		repo.write(file, content)
	}
	script, err := filepath.Abs("../../internal/autobuild/ask.gradle")
	if err != nil {
		t.Fatal(err)
	}
	answer := docker(t, "run", "--rm", "-v", repo.dir+":/src:ro", "-v", script+":/ask.gradle:ro", "--entrypoint", "sh", "ghcr.io/railwayapp/railpack-builder:mise-2026.12.12", "-c",
		`mise install java@21 >&2 && export JAVA_HOME=$(mise where java@21) LIFTOFF_JAVA_DIR=/tmp && cp -r /src /app && cd /app && sh ./gradlew -q -I /ask.gradle help >&2 && cat /tmp/answer`)
	got := map[string]bool{}
	for _, line := range strings.Split(answer, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.Contains([]string{"release", "missing", "toolchain"}, fields[0]) {
			continue // docker는 도구의 다른 출력도 돌려준다.
		}
		if fields[1] != "0" && line != "release 21" {
			got[fields[0]+" "+fields[1]] = true
		}
	}
	want := map[string]bool{}
	for _, line := range []string{"release 8", "release 25", "release 24", "release 23", "release 22", "release 20", "release 19", "missing 17", "missing 11", "missing 16", "missing 15"} {
		want[line] = true
	}
	if !maps.Equal(got, want) {
		t.Errorf("Gradle answers %v, want %v:\n%s", got, want, answer)
	}
}

func with(files map[string]string, name, content string) map[string]string {
	all := map[string]string{name: content}
	for file, c := range files {
		all[file] = c
	}
	return all
}
