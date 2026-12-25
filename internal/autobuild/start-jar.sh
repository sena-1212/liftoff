# 실행할 JAR를 골라 그 경로를 .liftoff-start-jar에 적는다. /app에서 빌드가 끝난 뒤 돈다.
# 매니페스트에 Main-Class가 있는 것만 보고, 얕은 폴더의 모듈, 모듈의 이름순, 큰 파일(의존성이 든 JAR) 순서로 고른다.
set -eu
export LC_ALL=C
find . -type f -regex '.*/\(target\|build/libs\|quarkus-app\)/[^/]*\.[jw]ar' -printf '%s\t%p\n' | while IFS='	' read -r size jar; do
    unzip -p "$jar" META-INF/MANIFEST.MF 2>/dev/null | grep -qi '^Main-Class:' || continue
    module=${jar%/target/*}
    module=${module%/build/*}
    printf '%s\t%s\t%s\t%s\n' "$(printf '%s' "$module" | tr -dc / | wc -c)" "$module" "$size" "${jar#./}"
done | sort -t '	' -k1,1n -k2,2 -k3,3nr -k4,4 | cut -f 4- >/tmp/executable-jars
if ! [ -s /tmp/executable-jars ]; then
    echo "No executable JAR found: no JAR in target or build/libs has a Main-Class. Set RAILPACK_START_CMD or add a Procfile."
    exit 1
fi
head -n 1 /tmp/executable-jars >.liftoff-start-jar
echo "Start JAR: $(cat .liftoff-start-jar)"
if [ "$(wc -l </tmp/executable-jars)" -gt 1 ]; then
    echo "Other executable JARs:"
    tail -n +2 /tmp/executable-jars
    echo "To start another one, set RAILPACK_START_CMD or add a Procfile."
fi
