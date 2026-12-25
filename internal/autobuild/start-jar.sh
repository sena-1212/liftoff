# 실행할 JAR를 골라 그 경로를 .liftoff-start-jar에 적는다. /app에서 빌드가 끝난 뒤 돈다.
# 매니페스트에 Main-Class가 있는 것만 보고, 얕은 폴더의 모듈, 모듈의 이름순, 큰 파일(의존성이 든 JAR) 순서로 고른다.
set -eu
export LC_ALL=C
jars=$(mktemp)
trap 'rm -f "$jars"' EXIT
find . -type f -regex '.*/\(target\|build/libs\|quarkus-app\)/[^/]*\.[jw]ar' -printf '%s\t%p\n' | while IFS='	' read -r size jar; do
    unzip -p "$jar" META-INF/MANIFEST.MF 2>/dev/null | grep -qi '^Main-Class:' || continue
    module=${jar%/target/*}
    module=${module%/build/*}
    printf '%s\t%s\t%s\t%s\n' "$(printf '%s' "$module" | tr -dc / | wc -c)" "$module" "$size" "${jar#./}"
done | sort -t '	' -k1,1n -k2,2 -k3,3nr -k4,4 | cut -f 4- >"$jars"
if ! [ -s "$jars" ]; then
    echo "No executable JAR found: no JAR in target or build/libs has a Main-Class. Set RAILPACK_START_CMD or add a Procfile."
    exit 1
fi
jar=$(head -n 1 "$jars")
printf '%s\n' "$jar" >.liftoff-start-jar
echo "Start JAR: $jar"
if [ "$(wc -l <"$jars")" -gt 1 ]; then
    echo "Other executable JARs:"
    tail -n +2 "$jars"
    echo "To start another one, set RAILPACK_START_CMD or add a Procfile."
fi
# Gradle이 스스로 받은 더 새 JDK로 컴파일했으면 앱을 띄울 JDK로는 실행되지 않는다.
main=$(unzip -p "$jar" META-INF/MANIFEST.MF | tr -d '\r' | sed -n 's/^Start-Class: //p; s/^Main-Class: //p' | tr . /)
for class in $main; do
    needs=$(unzip -p "$jar" "$class.class" "BOOT-INF/classes/$class.class" 2>/dev/null | head -c 8 | od -An -tu1 | awk 'NF == 8 { print $7 * 256 + $8 - 44 }')
    runs=$(java -XshowSettings:properties -version 2>&1 | sed -n 's/^ *java.specification.version = \(1\.\)\{0,1\}//p')
    if [ "${needs:-0}" -gt "${runs:-99}" ]; then
        echo "The app is compiled for release version $needs, but it would run on Java $runs."
        exit 1
    fi
done
